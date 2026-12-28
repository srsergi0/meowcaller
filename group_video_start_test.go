package meowcaller

import (
	"context"
	"testing"

	waBinary "github.com/polymorfa/hypermeow/binary"
	"github.com/polymorfa/hypermeow/types"
	"github.com/purpshell/meowcaller/signaling"
)

func testEngineWithGroupCall(media string) (*engine, *Call, *[]waBinary.Node) {
	eng, call := testEngineWithOutgoingCall()
	m := eng.calls["CID"]
	m.group = true
	m.from = types.NewJID("CID", "call")
	m.localVideo = false
	m.groupUpdate = &groupCallUpdate{CallID: "CID", Media: media}
	m.videoTx = &videoSender{}
	var sent []waBinary.Node
	eng.sendCallNode = func(_ context.Context, node waBinary.Node) error {
		sent = append(sent, node)
		return nil
	}
	return eng, call, &sent
}

func TestGroupStartVideoAnnouncesEnabledWithoutUpgradeHandshake(t *testing.T) {
	eng, call, sent := testEngineWithGroupCall("video")
	if err := call.StartVideo(); err != nil {
		t.Fatalf("StartVideo: %v", err)
	}
	if len(*sent) != 1 {
		t.Fatalf("sent %d stanzas, want 1", len(*sent))
	}
	video := (*sent)[0].GetChildren()[0]
	if video.AttrGetter().Int("state") != signaling.VideoStateEnabled {
		t.Fatalf("group StartVideo sent state %v, want %d (enabled), not an upgrade request", video.Attrs["state"], signaling.VideoStateEnabled)
	}
	if to := (*sent)[0].AttrGetter().JID("to"); to.Server != "call" {
		t.Fatalf("group video state to %v, want the call JID", to)
	}
	if active, gated := senderVideoState(eng.calls["CID"].videoTx); !active || gated {
		t.Fatalf("group sender active:%v gated:%v, want active and ungated", active, gated)
	}
	if !call.IsSendingVideo() {
		t.Fatal("call not marked as sending video")
	}
}

func TestAudioGroupStartVideoIsRefused(t *testing.T) {
	_, call, sent := testEngineWithGroupCall("audio")
	if err := call.StartVideo(); err == nil {
		t.Fatal("StartVideo in an audio group succeeded")
	}
	if len(*sent) != 0 {
		t.Fatalf("audio group StartVideo sent %d stanzas", len(*sent))
	}
}

// In a group call no member's video state touches our camera: a 4 announces nothing and
// turns nothing on, and no state turns a running camera off. The states still reach
// OnVideoState. A 1:1 call whose roster names only the peer stays a 1:1 call.
func TestInboundVideoStatesInAGroupCall(t *testing.T) {
	for _, tc := range []struct {
		name            string
		group, peerOnly bool
		camera          bool // ours is on
		wantOn          bool // after a member's 4
	}{
		{"group, camera on", true, false, true, true},
		{"group, camera off", true, false, false, false},
		{"a roster of the peer alone", true, true, false, true},
		{"1:1", false, false, false, true},
	} {
		for _, state := range []int{signaling.VideoStateDisabled, signaling.VideoStateUpgradeRequest,
			signaling.VideoStateUpgradeAccept, signaling.VideoStateUpgradeReject, signaling.VideoStateStopped,
			signaling.VideoStateUpgradeCancel, signaling.VideoStateUpgradeRequestV2} {
			eng, call := testEngineWithOutgoingCall()
			m := eng.calls[call.ID()]
			m.group, m.peerOnly, m.localVideo = tc.group, tc.peerOnly, tc.camera
			m.videoTx = &videoSender{active: tc.camera}
			sent, keyframes, got := 0, 0, -1
			eng.sendCallNode = func(context.Context, waBinary.Node) error { sent++; return nil }
			call.OnVideoKeyframeRequest(func() { keyframes++ })
			call.OnVideoState(func(s VideoState) { got = s.Raw })

			eng.onVideoStanza(videoStateNode(state))

			want, announced := tc.camera, 0
			if state == signaling.VideoStateUpgradeAccept {
				want = tc.wantOn
				if !tc.group || tc.peerOnly {
					announced = 1
				}
			}
			if active, _ := senderVideoState(m.videoTx); active != want || call.IsSendingVideo() != want ||
				sent != announced || keyframes != announced {
				t.Errorf("%s, state %d: our camera on %v (sending %v), %d stanzas, %d keyframe requests; want %v, %d of each",
					tc.name, state, active, call.IsSendingVideo(), sent, keyframes, want, announced)
			}
			if got != state {
				t.Errorf("%s, state %d: OnVideoState got %d", tc.name, state, got)
			}
		}
	}
}

// A roster of the peer alone, by LID or number, leaves a 1:1 call one; a second member makes it
// a group call for good, and a call placed as a group call is one from the start.
func TestMultiPartyFollowsTheRoster(t *testing.T) {
	self, number := mediaTestJID("111", 0), types.NewJID("999", types.DefaultUserServer)
	peer, second := mediaTestJID("222", 0), mediaTestJID("333", 0)
	eng, call := testEngineWithOutgoingCall()
	eng.c.ownGroupJIDs = func() []types.JID { return []types.JID{self, number} }
	tx := uint32(0)
	roster := func(jids ...types.JID) {
		tx++
		update := groupCallUpdate{CallID: call.ID(), TransactionID: tx}
		for _, jid := range jids {
			update.Participants = append(update.Participants, groupCallParticipant{JID: jid, State: "connected"})
		}
		if !eng.applyGroupUpdate(update) {
			t.Fatalf("roster %d was not applied", tx)
		}
	}
	for i, step := range []struct {
		jids []types.JID
		want bool
	}{{[]types.JID{self, peer}, false}, {[]types.JID{number, peer}, false}, {[]types.JID{self, peer, second}, true}, {[]types.JID{self, peer}, true}} {
		if roster(step.jids...); eng.multiParty(call.ID()) != step.want {
			t.Errorf("after roster %d multiParty = %t, want %t", i+1, !step.want, step.want)
		}
	}
	eng, call = testEngineWithOutgoingCall()
	eng.c.ownGroupJIDs = func() []types.JID { return []types.JID{self} }
	eng.calls[call.ID()].group = true
	if roster(self, peer); !eng.multiParty(call.ID()) {
		t.Error("a call placed as a group call became a 1:1 call")
	}
}
