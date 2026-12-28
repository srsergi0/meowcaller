package meowcaller

import (
	"bytes"
	"encoding/binary"
	"slices"
	"testing"

	"github.com/polymorfa/hypermeow/types"
	"github.com/purpshell/meowcaller/rtp"
	"github.com/purpshell/meowcaller/srtp"
)

// carrier is one packet of sender's stream in slot with audio behind media.
func carrier(t *testing.T, callKey []byte, sender types.JID, slot uint32, payloadType uint8, seq uint16, media, audio []byte) []byte {
	t.Helper()
	id := rtp.FormatE2ESrtpParticipantID(sender.String())
	keys, err := srtp.DeriveE2eKeys(callKey, id)
	if err != nil {
		t.Fatal(err)
	}
	ssrc, err := rtp.DeriveWasmParticipantSsrc("CID", id, slot)
	if err != nil {
		t.Fatal(err)
	}
	packet := rtp.EncodeRtpHeader(&rtp.RtpHeader{
		Marker: true, PayloadType: payloadType, SequenceNumber: seq, Ssrc: ssrc,
		VideoExtension: &rtp.VideoRtpExtension{MediaFrameInfo: 0x21},
	})
	binary.BigEndian.PutUint16(packet[14:], binary.BigEndian.Uint16(packet[14:])+1)
	packet = append(packet, 0x71, byte(len(media)>>8), byte(len(media)), 0)
	sealed, err := srtp.CryptPayload(&keys, ssrc, seq, 0, append(slices.Clone(media), audio...))
	if err != nil {
		t.Fatal(err)
	}
	return srtp.AppendWarpMITag(keys.AuthKey[:], append(packet, sealed...), 0, srtp.WarpMITagLen)
}

// A member's voice inside a video or FEC packet is decoded as if it had come alone, once, and
// only in its own sender's packets; the video is without it. A 1:1 call keeps its bytes.
func TestAudioCarriedByOtherPackets(t *testing.T) {
	const fecSlot, fecType = 3, 103
	callKey := iota32()
	self, peer := mediaTestJID("111111111111111", 14), mediaTestJID("222222222222222", 0)
	added, pending := mediaTestJID("333333333333333", 43), mediaTestJID("444444444444444", 63)
	registry, err := newParticipantReceiveRegistry("CID", callKey, self.String(), peer.String(),
		func() participantAudioDecoder { return &recordingParticipantDecoder{} })
	if err != nil {
		t.Fatal(err)
	}
	if err = registry.ApplyGroupUpdate(mediaTestGroupUpdate(self, peer, added, pending, 16, true)); err != nil {
		t.Fatal(err)
	}
	ssrcOf := func(jid types.JID) uint32 {
		ssrc, err := rtp.DeriveWasmParticipantSsrc("CID", rtp.FormatE2ESrtpParticipantID(jid.String()), 0)
		if err != nil {
			t.Fatal(err)
		}
		return ssrc
	}
	voice := func(payloadType uint8, seq uint16, ssrc uint32, payload ...byte) []byte {
		return append(rtp.EncodeRtpHeader(&rtp.RtpHeader{PayloadType: payloadType, SequenceNumber: seq, Ssrc: ssrc}), payload...)
	}
	slice := []byte{0x41, 1, 2, 3}
	decoder := registry.bySSRC[ssrcOf(added)].decoder.(*recordingParticipantDecoder)
	video := func(seq uint16, audio []byte) *decodedParticipantAudio {
		t.Helper()
		got, ok := registry.UnprotectVideo(carrier(t, callKey, added, rtp.VideoSlotWord, rtp.RtpPayloadTypeH264, seq, slice, audio), true)
		if !ok || !bytes.Equal(got.Payload, slice) {
			t.Fatalf("video packet %d: ok %t, payload %x, want %x", seq, ok, got.Payload, slice)
		}
		return got.Audio
	}

	if got := video(1, voice(120, 10, ssrcOf(added), 0x50, 1)); got == nil || got.Sequence != 10 || got.DeviceJID != added {
		t.Fatalf("audio in a video packet = %+v", got)
	}
	fec := carrier(t, callKey, added, fecSlot, fecType, 1, slice, voice(121, 11, ssrcOf(added), 0, 0x50, 2))
	if got := registry.UnprotectAuxiliary(fec); got == nil || got.Sequence != 11 {
		t.Fatalf("RED audio in a FEC packet = %+v", got)
	}
	if want := [][]byte{{0x50, 1}, {0x50, 2}}; !slices.EqualFunc(decoder.payloads, want, bytes.Equal) {
		t.Fatalf("decoder got %x, want %x", decoder.payloads, want)
	}
	if video(2, voice(120, 10, ssrcOf(added), 0x50, 1)) != nil {
		t.Error("a repeated audio packet was decoded again")
	}
	if video(3, voice(120, 20, ssrcOf(peer), 0x50, 1)) != nil {
		t.Error("one member's packet spoke for another")
	}
	if !registry.lateAudio(rtp.RtpHeader{Ssrc: ssrcOf(added), SequenceNumber: 11}) {
		t.Error("audio already heard carried would be decoded again when sent alone")
	}

	one := voice(120, 7, ssrcOf(peer), 0x50, 1)
	got, ok := registry.UnprotectVideo(carrier(t, callKey, peer, rtp.VideoSlotWord, rtp.RtpPayloadTypeH264, 1, slice, one), false)
	if !ok || got.Audio != nil || !bytes.Equal(got.Payload, slices.Concat(slice, one)) {
		t.Errorf("1:1 video with audio: ok %t, audio %v, payload %x", ok, got.Audio, got.Payload)
	}
}

// The audio stream's rollover counter follows audio that only other packets carried.
func TestCarriedAudioAdvancesRollover(t *testing.T) {
	callKey := iota32()
	pipe, err := NewMediaPipeline(callKey, "1:1@lid", "2:1@lid", 1, FrameSamples)
	if err != nil {
		t.Fatal(err)
	}
	for _, seq := range []uint16{65534, 65535, 0, 1} {
		if !pipe.acceptCarried(seq) {
			t.Fatalf("carried %d refused", seq)
		}
	}
	keys, err := srtp.DeriveE2eKeys(callKey, rtp.FormatE2ESrtpParticipantID("2:1@lid"))
	if err != nil {
		t.Fatal(err)
	}
	packet := rtp.EncodeRtpHeader(&rtp.RtpHeader{PayloadType: 120, SequenceNumber: 2, Ssrc: 1})
	sealed, err := srtp.CryptPayload(&keys, 1, 2, 1, []byte{1, 2, 3})
	if err != nil {
		t.Fatal(err)
	}
	if _, got, ok := pipe.UnprotectAudio(srtp.AppendWarpMITag(keys.AuthKey[:], append(packet, sealed...), 1, srtp.WarpMITagLen)); !ok || !bytes.Equal(got, []byte{1, 2, 3}) {
		t.Fatal("audio sent alone after a wrap of carried audio was not read")
	}
	var fresh MediaPipeline
	fresh.recvRoc.CommitRoc(0, 1)
	if fresh.acceptCarried(65000) {
		t.Error("a packet from before the stream's start was accepted")
	}
}
