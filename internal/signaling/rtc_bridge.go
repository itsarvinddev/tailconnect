package signaling

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"strings"
	"time"

	"github.com/itsarvinddev/tailconnect/internal/capture"
	"github.com/itsarvinddev/tailconnect/internal/clipboard"
	"github.com/itsarvinddev/tailconnect/internal/input"
	"github.com/itsarvinddev/tailconnect/internal/notify"
	"github.com/itsarvinddev/tailconnect/internal/overlay"
	"github.com/itsarvinddev/tailconnect/internal/protocol"
	"github.com/itsarvinddev/tailconnect/internal/rtc"
	"github.com/itsarvinddev/tailconnect/internal/storage"
	"github.com/itsarvinddev/tailconnect/internal/tailnet"
)

type sdpPayload struct {
	SDP string `json:"sdp"`
}

func (s *Server) initRTCBridge(iceCfg rtc.ICEConfig) {
	router := rtc.NewDataChannelRouter()

	register := func(label rtc.DataChannelLabel, handle rtc.DataChannelHandler) {
		_ = router.Register(label, func(ctx context.Context, roomID, peerID string, payload []byte) error {
			if !s.manager.isApproved(roomID, peerID) {
				return errors.New("approved room participant required")
			}
			return handle(ctx, roomID, peerID, payload)
		})
	}

	register(rtc.ChannelInput, func(ctx context.Context, roomID, peerID string, payload []byte) error {
		if protocol.IsBinaryInputFrame(payload) {
			ev, err := protocol.DecodeInputBinary(payload)
			if err != nil {
				return err
			}
			return s.handleBidirectionalInput(ctx, roomID, peerID, ev, false)
		}
		var ev protocol.InputEvent
		if err := protocol.DecodeJSON(payload, &ev); err != nil {
			return err
		}
		return s.handleBidirectionalInput(ctx, roomID, peerID, ev, false)
	})

	register(rtc.ChannelControl, func(ctx context.Context, roomID, peerID string, payload []byte) error {
		if protocol.IsBinaryInputFrame(payload) {
			ev, err := protocol.DecodeInputBinary(payload)
			if err != nil {
				return err
			}
			return s.handleBidirectionalInput(ctx, roomID, peerID, ev, true)
		}
		var msg protocol.ControlMessage
		if err := protocol.DecodeJSON(payload, &msg); err != nil {
			return err
		}
		if s.rtc == nil {
			return nil
		}
		switch msg.Kind {
		case "input_reliable":
			if msg.Input == nil {
				return nil
			}
			return s.handleBidirectionalInput(ctx, roomID, peerID, *msg.Input, true)
		case protocol.ControlKeyframeRequest:
			s.rtc.RequestRoomKeyframe(roomID)
		case "quality_request":
			if st, ok := s.rtc.StatsForPeer(roomID, peerID); ok {
				ps := s.viewerQualityStats(roomID, st)
				if peerID == rtc.HostMeetPeerID && !s.rtc.HasSimulcastCamera(roomID, peerID) {
					ps.CameraAudience = cameraAudienceLimit(s.rtc.ViewerStatsForRoom(roomID))
				}
				granted := s.inputGuard.CanInject(peerID)
				s.sendControlToPeer(ctx, roomID, peerID, protocol.ControlMessage{
					Kind:         "quality_stats",
					InputGranted: &granted,
					Stats:        &ps,
					SentAt:       time.Now().UTC(),
				})
			}
		case "latency_request":
			if msg.Latency == nil {
				return nil
			}
			now := time.Now()
			report, ok := s.rtc.FrameLatencyForPeer(roomID, peerID, msg.Latency.After, now)
			s.sendControlToPeer(ctx, roomID, peerID, protocol.ControlMessage{
				Kind:    "latency_stats",
				Latency: latencyProbeReply(*msg.Latency, report, ok, now),
				SentAt:  now.UTC(),
			})
		case "quality_override":
			granted := peerID == hostParticipantID || s.inputGuard.CanInject(peerID)
			if !granted && peerID != rtc.HostMeetPeerID {
				_, current, _, _ := s.roomQualityState(roomID)
				s.sendControlToPeer(ctx, roomID, peerID, protocol.ControlMessage{
					Kind:            "quality_override",
					InputGranted:    &granted,
					QualityOverride: current,
					SentAt:          time.Now().UTC(),
				})
				break
			}
			applied := s.applyManualQualityOverride(roomID, msg.QualityOverride, time.Now())
			s.sendControlToPeer(ctx, roomID, peerID, protocol.ControlMessage{
				Kind:            "quality_override",
				InputGranted:    &granted,
				QualityOverride: applied,
				SentAt:          time.Now().UTC(),
			})
		case "control_request":
			s.handleBidirectionalControlRequest(ctx, roomID, peerID, msg.TargetID)
		case "screen_share_update":
			sharing := msg.Sharing != nil && *msg.Sharing
			canControl := msg.CanRemoteControl != nil && *msg.CanRemoteControl
			s.setRoomScreenShare(ctx, roomID, peerID, sharing, canControl)
		case "peer_control_grant":
			granted := msg.InputGranted != nil && *msg.InputGranted
			_ = s.setPeerControlGrant(ctx, roomID, peerID, msg.ControllerID, granted)
		case "media_state":
			micOn := msg.MicOn != nil && *msg.MicOn
			camOn := msg.CamOn != nil && *msg.CamOn
			s.setPeerMediaState(ctx, roomID, peerID, micOn, camOn)
		case "remote_cursor":
			if msg.Cursor != nil {
				cur := *msg.Cursor
				senderActor := canonicalActorID(peerID)
				reportedActor := canonicalActorID(strings.TrimSpace(cur.ActorID))
				if !s.desktopCursorAllowed(ctx) || !s.canControlPeer(roomID, senderActor, reportedActor) {
					return input.ErrPermissionDenied
				}
				cur.ActorID = reportedActor
				cur.ActorName = s.resolveParticipantDisplayName(roomID, cur.ActorID)
				if cur.Color == "" {
					cur.Color = overlay.ColorForActor(cur.ActorID)
				}
				cur.SentAt = time.Now().UTC()
				if raw, err := json.Marshal(protocol.ControlMessage{
					Kind:   "remote_cursor",
					Cursor: &cur,
					SentAt: cur.SentAt,
				}); err == nil {
					s.rtc.BroadcastRoom(ctx, roomID, peerID, rtc.ChannelControl, raw)
				}
			}
		case "annotation":
			if msg.Annotation == nil {
				return nil
			}
			return s.handleAndBroadcastAnnotation(ctx, roomID, peerID, *msg.Annotation)
		case "stream_prefs":
			if msg.StreamPrefs == nil {
				return nil
			}
			prefs := msg.StreamPrefs
			if prefs.LowLatencyPlayout != nil {
				s.rtc.SetLowLatencyPlayout(roomID, peerID, *prefs.LowLatencyPlayout)
				if prefs.ViewerRefreshHz == 0 && prefs.NativeResolution == nil && prefs.PreferredCodec == "" && prefs.HDR == nil {
					return nil
				}
			}
			if prefs.ViewerRefreshHz != 0 {
				s.noteViewerRefresh(roomID, peerID, prefs.ViewerRefreshHz)
				if prefs.NativeResolution == nil && prefs.PreferredCodec == "" && prefs.HDR == nil {
					return nil
				}
			}
			if !s.inputGuard.CanInject(peerID) && peerID != hostParticipantID && peerID != rtc.HostMeetPeerID {
				return nil
			}
			go s.reconcileStreamPreferences(roomID, prefs)
		case "display_match":
			if msg.DisplayMatch == nil {
				return nil
			}
			result := s.matchHostDisplay(ctx, roomID, peerID, *msg.DisplayMatch)
			s.sendControlToPeer(ctx, roomID, peerID, protocol.ControlMessage{
				Kind:          "display_match_result",
				DisplayResult: &result,
				SentAt:        time.Now().UTC(),
			})
		case "display_restore":
			result := s.restoreHostDisplayForRoom(ctx, roomID, peerID)
			s.sendControlToPeer(ctx, roomID, peerID, protocol.ControlMessage{
				Kind:          "display_match_result",
				DisplayResult: &result,
				SentAt:        time.Now().UTC(),
			})
		case "cursor_visibility":
			if msg.ShowCursor == nil {
				return nil
			}
			if !s.inputGuard.CanInject(peerID) && peerID != hostParticipantID && peerID != rtc.HostMeetPeerID {
				return nil
			}
			want := *msg.ShowCursor
			s.captureMu.Lock()
			s.hostCursorOverride = &want
			s.captureMu.Unlock()
			s.syncHostCursorVisibility()
			if raw, err := json.Marshal(protocol.ControlMessage{
				Kind:       "cursor_visibility",
				ShowCursor: &want,
				SentAt:     time.Now().UTC(),
			}); err == nil {
				s.rtc.BroadcastRoom(ctx, roomID, "", rtc.ChannelControl, raw)
			}
		}
		return nil
	})

	register(rtc.ChannelChat, func(ctx context.Context, roomID, peerID string, payload []byte) error {
		var msg protocol.ChatMessage
		if err := protocol.DecodeJSON(payload, &msg); err != nil {
			return err
		}
		msg.RoomID = roomID
		msg.SenderID = canonicalActorID(peerID)
		msg.SenderName = s.resolveParticipantDisplayName(roomID, msg.SenderID)
		msg.SentAt = time.Now().UTC()
		if msg.MessageID == "" {
			msg.MessageID = "msg_" + peerID + "_" + msg.SentAt.Format("150405.000000")
		}
		if err := msg.Validate(); err != nil {
			return err
		}
		s.recordAndBroadcastChat(ctx, roomID, msg)
		return nil
	})

	register(rtc.ChannelClipboard, func(ctx context.Context, roomID, peerID string, payload []byte) error {
		if !s.canSyncClipboard(roomID, peerID) {
			return errors.New("active remote control permission is required for clipboard sync")
		}
		var ev protocol.ClipboardEvent
		if err := protocol.DecodeJSON(payload, &ev); err != nil {
			return err
		}
		if err := ev.Validate(); err != nil {
			return err
		}
		decoded, err := decodeClipboardContent(ev.ContentBase64)
		if err != nil {
			return err
		}
		if ev.ByteSize != int64(len(decoded)) || !strings.EqualFold(ev.SHA256, clipboard.ComputeSHA256(decoded)) {
			return errors.New("clipboard integrity check failed")
		}
		_, _, _, applyErr := s.applyClipboardUpdate(ctx, roomID, peerID, ev.MIMEType, decoded, ev.Sensitive)
		return applyErr
	})

	register(rtc.ChannelFileData, func(ctx context.Context, roomID, peerID string, payload []byte) error {
		return s.handleRTCFileData(ctx, roomID, peerID, payload)
	})

	s.rtc = rtc.NewManager(rtc.ManagerConfig{
		TailnetListen: func() (net.PacketConn, error) {
			listen := s.tailnetListen()
			if listen == nil {
				return nil, tailnet.ErrNodeNotReady
			}
			return listen()
		},
		ICE:           iceCfg,
		Router:        router,
		OnStateChange: s.logPeerConnection,
		OnICECandidate: func(roomID, peerID, candidateJSON string) {
			s.hub.SendTo(roomID, peerID, protocol.SignalEnvelope{
				Version:  protocol.Version,
				Type:     protocol.SignalICECandidate,
				RoomID:   roomID,
				SenderID: "p_host",
				TargetID: peerID,
				SentAt:   time.Now().UTC(),
				Payload:  json.RawMessage(candidateJSON),
			})
		},
		OnRenegotiateOffer: func(roomID, peerID, offerSDP string) {
			offerBytes, err := json.Marshal(sdpPayload{SDP: offerSDP})
			if err != nil {
				return
			}
			s.hub.SendTo(roomID, peerID, protocol.SignalEnvelope{
				Version:  protocol.Version,
				Type:     protocol.SignalSDPOffer,
				RoomID:   roomID,
				SenderID: "p_host",
				TargetID: peerID,
				SentAt:   time.Now().UTC(),
				Payload:  offerBytes,
			})
		},
		OnNativeKeyframeRequest: func() {
			if kr, ok := s.capturer.(capture.KeyframeRequester); ok {
				_ = kr.RequestKeyframe()
			}
		},
		OnViewerCodecCaps: func(roomID, _ string, _ rtc.PeerCodecCaps) {
			go s.reconcileStreamPreferences(roomID, nil)
		},
		OnChannelClose: s.releaseChannelInput,
		OnChannelOpen: func(roomID, peerID string, label rtc.DataChannelLabel) {
			if !s.manager.isApproved(roomID, peerID) {
				return
			}
			switch label {
			case rtc.ChannelControl:
				granted := s.inputGuard.CanInject(peerID)
				s.sendControlToPeer(context.Background(), roomID, peerID, protocol.ControlMessage{
					Kind:         "permission_update",
					InputGranted: &granted,
					SentAt:       time.Now().UTC(),
				})
				showCur := s.desiredHostShowCursor()
				s.sendControlToPeer(context.Background(), roomID, peerID, protocol.ControlMessage{
					Kind:       "cursor_visibility",
					ShowCursor: &showCur,
					SentAt:     time.Now().UTC(),
				})
				s.sendCursorShapeOnJoin(context.Background(), roomID, peerID)
				s.sendControlToPeer(context.Background(), roomID, peerID, s.currentStreamPrefsMessage(context.Background()))
				if _, override, _, ok := s.roomQualityState(roomID); ok && override != "auto" {
					s.sendControlToPeer(context.Background(), roomID, peerID, protocol.ControlMessage{
						Kind:            "quality_override",
						InputGranted:    &granted,
						QualityOverride: override,
						SentAt:          time.Now().UTC(),
					})
				}
				s.sendRoomShareStateToPeer(context.Background(), roomID, peerID)
			case rtc.ChannelChat:
				s.chatMu.RLock()
				history := append([]protocol.ChatMessage(nil), s.chatByRoom[roomID]...)
				s.chatMu.RUnlock()
				for _, msg := range history {
					if raw, err := json.Marshal(msg); err == nil {
						_ = s.rtc.SendToPeer(context.Background(), roomID, peerID, rtc.ChannelChat, raw)
					}
				}
			case rtc.ChannelFiles:
				if s.files != nil {
					actor := canonicalActorID(peerID)
					for _, tr := range s.files.ListTransfersForRoom(roomID) {
						if !s.canReadTransfer(tr, actor) {
							continue
						}
						if raw, err := json.Marshal(toProtocolTransfer(tr)); err == nil {
							_ = s.rtc.SendToPeer(context.Background(), roomID, peerID, rtc.ChannelFiles, raw)
						}
					}
				}
			case rtc.ChannelFileData:
				s.sendFileDataReady(context.Background(), roomID, peerID)
			case rtc.ChannelClipboard:
				if !s.canSyncClipboard(roomID, peerID) {
					break
				}
				var latest *protocol.ClipboardEvent
				if events := s.roomClipboardEvents(roomID, peerID); len(events) > 0 {
					ev := events[0]
					latest = &ev
				}
				if latest != nil {
					if raw, err := json.Marshal(latest); err == nil {
						_ = s.rtc.SendToPeer(context.Background(), roomID, peerID, rtc.ChannelClipboard, raw)
					}
				}
			}
		},
	})

	s.hub.removeHostPeer = s.rtc.RemovePeer
	s.startAdaptiveLoop()
}

func (s *Server) applyRoomTransportPolicy(roomID string) {
	if s.rtc == nil || roomID == "" {
		return
	}
	room, _, err := s.manager.lookupRoomMember(roomID, "")
	if err != nil {
		return
	}
	s.rtc.SetRoomTailnetOnly(roomID, room.Mode == protocol.RoomModePrivateTailnet)
}

func (s *Server) handleHostSignalingEnvelope(ctx context.Context, client *wsClient, env protocol.SignalEnvelope) bool {
	if s.rtc == nil || env.TargetID != "p_host" {
		return false
	}

	if client.participantID == hostParticipantID {
		s.hub.hostMediaMu.Lock()
		defer s.hub.hostMediaMu.Unlock()
		if s.hub.current(client) != client {
			return true
		}
	}
	switch env.Type {
	case protocol.SignalSDPOffer:
		var offer sdpPayload
		if err := json.Unmarshal(env.Payload, &offer); err != nil || strings.TrimSpace(offer.SDP) == "" {
			s.sendWSError(client, "invalid_sdp", "sdp_offer payload must contain non-empty sdp")
			return true
		}
		s.applyRoomTransportPolicy(client.roomID)
		answerSDP, err := s.rtc.HandleOfferFrom(ctx, client.roomID, client.participantID, offer.SDP, client.sameMachine)
		if errors.Is(err, rtc.ErrOfferCollision) {
			return true
		}
		if err != nil {
			s.sendWSError(client, "rtc_offer_failed", err.Error())
			return true
		}
		if !s.manager.isApproved(client.roomID, client.participantID) {
			s.rtc.RemovePeer(client.roomID, client.participantID)
			return true
		}
		answerBytes, _ := json.Marshal(sdpPayload{SDP: answerSDP})
		s.hub.SendTo(client.roomID, client.participantID, protocol.SignalEnvelope{
			Version:  protocol.Version,
			Type:     protocol.SignalSDPAnswer,
			RoomID:   client.roomID,
			SenderID: "p_host",
			TargetID: client.participantID,
			SentAt:   time.Now().UTC(),
			Payload:  answerBytes,
		})
		return true

	case protocol.SignalSDPAnswer:
		var answer sdpPayload
		if err := json.Unmarshal(env.Payload, &answer); err != nil || strings.TrimSpace(answer.SDP) == "" {
			s.sendWSError(client, "invalid_sdp", "sdp_answer payload must contain non-empty sdp")
			return true
		}
		if err := s.rtc.HandleAnswer(ctx, client.roomID, client.participantID, answer.SDP); err != nil {
			s.sendWSError(client, "rtc_answer_failed", err.Error())
		}
		return true

	case protocol.SignalICECandidate:
		if len(env.Payload) > 0 {
			_ = s.rtc.HandleICECandidate(ctx, client.roomID, client.participantID, string(env.Payload))
		}
		return true
	default:
		return false
	}
}

func (s *Server) handleUpdatePermissions(w http.ResponseWriter, r *http.Request) {
	roomID := r.PathValue("id")
	var req protocol.UpdatePermissionRequest
	if err := decodeStrictJSON(r.Body, &req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_json", err.Error())
		return
	}
	if err := req.Validate(); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}
	if isHostAuthorityPeerID(req.ParticipantID) {
		writeError(w, http.StatusBadRequest, "host_self_input_blocked", "cannot grant remote HID injection to the local host preview")
		return
	}

	owner, allowed := s.inputApprover(w, r, req.GrantInput)
	if !allowed {
		return
	}
	participant, err := s.setHostInputGrantWithControl(r.Context(), roomID, req.ParticipantID, req.GrantInput, owner)
	if err != nil {
		writeManagerError(w, err)
		return
	}

	granted := req.GrantInput
	s.sendControlToPeer(r.Context(), roomID, participant.ID, protocol.ControlMessage{
		Kind:         "permission_update",
		InputGranted: &granted,
		SentAt:       time.Now().UTC(),
	})
	s.syncHostOverlayHUD()
	s.broadcastRoomShareState(r.Context(), roomID)

	if payload, err := json.Marshal(map[string]any{
		"participant":   participant,
		"input_granted": granted,
	}); err == nil {
		env := protocol.SignalEnvelope{
			Version:  protocol.Version,
			Type:     protocol.SignalPermissionUpdate,
			RoomID:   roomID,
			SenderID: "p_host",
			TargetID: participant.ID,
			SentAt:   time.Now().UTC(),
			Payload:  payload,
		}
		s.hub.SendTo(roomID, participant.ID, env)
		s.hub.BroadcastRoom(roomID, participant.ID, env)
	}

	action := "input.revoked"
	if req.GrantInput {
		action = "input.granted"
	}
	s.recordAudit(r.Context(), roomID, "p_host", action, map[string]any{
		"participant_id": participant.ID,
		"display_name":   participant.DisplayName,
		"grant_input":    req.GrantInput,
	})

	writeJSON(w, http.StatusOK, protocol.JoinRoomResponse{
		RoomID:      roomID,
		Participant: participant,
	})
}

func (s *Server) handlePanicRevoke(w http.ResponseWriter, r *http.Request) {
	panicCount, revokedRoomPeers, err := s.executePanicRevoke(r.Context(), "api")
	if err != nil {
		writeError(w, http.StatusInternalServerError, "panic_revoke_failed", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, protocol.PanicRevokeResponse{
		PanicCount:   panicCount,
		RevokedPeers: revokedRoomPeers,
	})
}

func (s *Server) executePanicRevoke(ctx context.Context, source string) (uint64, int, error) {
	var grantedBefore int
	revokedRoomPeers := s.manager.revokeAllInputGrants(func() {
		grantedBefore = len(s.inputGuard.GrantedPeers())
		_ = s.inputGuard.PanicRevoke(ctx, nil)
	})
	if grantedBefore > revokedRoomPeers {
		revokedRoomPeers = grantedBefore
	}

	var panicErr error
	if s.injector != nil {
		panicErr = s.injector.ReleaseAll(ctx)
	}
	s.revokeSecureDesktop()
	if panicErr != nil && !errors.Is(panicErr, input.ErrNotImplemented) {
		return 0, 0, panicErr
	}
	s.closeInjectorIfIdle()
	if s.overlay != nil {
		s.overlay.SetRemoteControl(false, nil, false)
	}

	granted := false
	if s.rtc != nil {
		if raw, err := json.Marshal(protocol.ControlMessage{
			Kind:         "panic_cut",
			InputGranted: &granted,
			Reason:       "host_panic_revoke",
			SentAt:       time.Now().UTC(),
		}); err == nil {
			s.rtc.BroadcastAll(ctx, rtc.ChannelControl, raw)
		}
	}

	for _, room := range s.manager.ListRooms() {
		if payload, err := json.Marshal(map[string]any{
			"panic_cut":     true,
			"input_granted": false,
		}); err == nil {
			s.hub.BroadcastRoom(room.ID, "", protocol.SignalEnvelope{
				Version:  protocol.Version,
				Type:     protocol.SignalPermissionUpdate,
				RoomID:   room.ID,
				SenderID: "p_host",
				SentAt:   time.Now().UTC(),
				Payload:  payload,
			})
		}
		s.broadcastRoomShareState(ctx, room.ID)
	}

	panicCount := s.inputGuard.PanicCount()
	if s.store != nil {
		_ = s.store.AppendAuditLog(ctx, storage.AuditLogRecord{
			ActorID:    "p_host",
			Action:     "input.panic_revoke",
			DetailJSON: mustJSON(map[string]any{"revoked_peers": revokedRoomPeers, "panic_count": panicCount, "source": source}),
			CreatedAt:  time.Now().UTC(),
		})
	}

	s.sendHostNotification(notify.Message{
		Title:   "TailConnect — Panic Cut Activated",
		Body:    "All remote keyboard and mouse permissions have been immediately revoked.",
		Urgency: notify.UrgencyCritical,
		Key:     "panic_cut",
	})
	return panicCount, revokedRoomPeers, nil
}

func (s *Server) updateDesktopPointer(ctx context.Context, roomID, peerID string, ev protocol.InputEvent, dualMode bool) {
	hasPosition := ev.Kind == protocol.InputMouseMove || ev.X > 0 || ev.Y > 0
	if dualMode {
		if hasPosition {
			s.overlay.UpdateCursor(protocol.RemoteCursorEvent{
				ActorID:   peerID,
				ActorName: s.resolveParticipantDisplayName(roomID, peerID),
				Color:     overlay.ColorForActor(peerID),
				X:         ev.X,
				Y:         ev.Y,
				Clicking:  ev.Kind == protocol.InputMouseButton && ev.Pressed,
				DualMode:  true,
				Visible:   true,
				SentAt:    time.Now().UTC(),
			})
			s.broadcastRemoteCursor(ctx, roomID, peerID, ev, true)
		}
		if ev.Kind == protocol.InputMouseMove {
			return
		}
	} else if s.overlay.HideCursorIfActive(peerID) {
		s.broadcastHideRemoteCursor(ctx, roomID, peerID)
	}

	if hasPosition {
		s.overlay.RecordRemotePointer(ev.X, ev.Y)
	}
	if ev.Kind == protocol.InputMouseButton && s.overlay.PrepareRemoteClick(ev.X, ev.Y) {
		time.Sleep(15 * time.Millisecond)
	}
}

func (s *Server) releaseChannelInput(roomID, peerID string, label rtc.DataChannelLabel) {
	if (label == rtc.ChannelInput || label == rtc.ChannelControl) && s.injector != nil && s.canDispatchInput(roomID, peerID) {
		_ = s.injector.ReleaseAll(context.Background())
	}
}

func (s *Server) canDispatchInput(roomID, peerID string) bool {
	_, p, err := s.manager.lookupRoomMember(roomID, peerID)
	return err == nil && p.ApprovalState == protocol.ApprovalApproved && p.InputGranted && s.inputGuard.CanInject(peerID)
}

func (s *Server) handlePeerInputEvent(ctx context.Context, roomID, peerID string, ev protocol.InputEvent) error {
	if s.macViewer != nil {
		if !s.macViewer.gate.TryRLock() {
			return input.ErrPermissionDenied
		}
		defer s.macViewer.gate.RUnlock()
	}
	if isHostAuthorityPeerID(peerID) {
		granted := false
		s.sendControlToPeer(ctx, roomID, peerID, protocol.ControlMessage{
			Kind:         "input_denied",
			InputGranted: &granted,
			Reason:       "host_local_preview",
			SentAt:       time.Now().UTC(),
		})
		return input.ErrPermissionDenied
	}
	if !s.canDispatchInput(roomID, peerID) {
		granted := false
		s.sendControlToPeer(ctx, roomID, peerID, protocol.ControlMessage{
			Kind:         "input_denied",
			InputGranted: &granted,
			Reason:       "view_only",
			SentAt:       time.Now().UTC(),
		})
		return input.ErrPermissionDenied
	}
	if s.overlay != nil && s.overlay.IsPaused() {
		return nil
	}
	if ev.Kind == protocol.InputSecureAttention {
		return s.handleSecureAttention(ctx, roomID, peerID, ev)
	}

	if s.overlay != nil && (ev.Kind == protocol.InputMouseMove || ev.Kind == protocol.InputMouseButton) && ev.Validate() == nil {
		desktop := s.desktopCursorAllowed(ctx)
		if !s.canDispatchInput(roomID, peerID) {
			return input.ErrPermissionDenied
		}
		if s.overlay.IsPaused() {
			return nil
		}
		dualMode := s.overlay.IsLocalMouseActive()
		if desktop {
			s.updateDesktopPointer(ctx, roomID, peerID, ev, dualMode)
		}
		if dualMode && ev.Kind == protocol.InputMouseMove {
			return nil
		}
	}

	if ctx.Err() != nil || !s.canDispatchInput(roomID, peerID) {
		return input.ErrPermissionDenied
	}
	lockedMove, err := s.guardedInput.InjectForPeerWithResult(ctx, peerID, ev)
	if err != nil {
		s.inputErrMu.Lock()
		s.lastInputErr = err.Error()
		s.inputErrMu.Unlock()
		if errors.Is(err, input.ErrNotImplemented) {
			granted := true
			s.sendControlToPeer(ctx, roomID, peerID, protocol.ControlMessage{
				Kind:         "input_denied",
				InputGranted: &granted,
				Reason:       "host_os_input_unavailable",
				SentAt:       time.Now().UTC(),
			})
			return nil
		}
		granted := true
		s.sendControlToPeer(ctx, roomID, peerID, protocol.ControlMessage{
			Kind:         "input_denied",
			InputGranted: &granted,
			Reason:       err.Error(),
			SentAt:       time.Now().UTC(),
		})
		return err
	}
	s.inputInjected.Add(1)
	s.inputErrMu.Lock()
	s.lastInputErr = ""
	s.inputErrMu.Unlock()
	if lockedMove && ctx.Err() == nil {
		now := time.Now()
		if s.inputGuard.AllowLockedMoveNotice(peerID, now) {
			s.sendControlToPeer(ctx, roomID, peerID, protocol.ControlMessage{
				Kind: "locked_pointer_moved", SentAt: now.UTC(),
			})
		}
	}
	switch ev.Kind {
	case protocol.InputMouseWheel, protocol.InputKeyDown, protocol.InputTypeText:
		s.scheduleStaticRefinement()
	case protocol.InputMouseButton:
		if !ev.Pressed {
			s.scheduleStaticRefinement()
		}
	}
	return nil
}

const (
	defaultStaticRefineDelay    = 450 * time.Millisecond
	defaultStaticRefineCooldown = 1500 * time.Millisecond
)

func (s *Server) scheduleStaticRefinement() {
	if s.capturer == nil {
		return
	}
	if _, ok := s.capturer.(capture.KeyframeRequester); !ok {
		return
	}

	s.staticRefineMu.Lock()
	if s.staticRefineClosed {
		s.staticRefineMu.Unlock()
		return
	}
	delay := s.staticRefineDelay
	if delay <= 0 {
		delay = defaultStaticRefineDelay
	}
	cooldown := s.staticRefineCooldown
	if cooldown <= 0 {
		cooldown = defaultStaticRefineCooldown
	}
	if s.staticRefineTimer != nil {
		s.staticRefineTimer.Stop()
	}
	s.staticRefineSeq++
	seq := s.staticRefineSeq
	s.staticRefineTimer = time.AfterFunc(delay, func() {
		s.fireStaticRefinement(seq, cooldown)
	})
	s.staticRefineMu.Unlock()
}

func (s *Server) fireStaticRefinement(seq uint64, cooldown time.Duration) {
	s.staticRefineMu.Lock()
	if s.staticRefineClosed || seq != s.staticRefineSeq {
		s.staticRefineMu.Unlock()
		return
	}
	now := time.Now()
	if !s.lastStaticRefine.IsZero() && now.Sub(s.lastStaticRefine) < cooldown {
		s.staticRefineTimer = nil
		s.staticRefineMu.Unlock()
		return
	}
	s.lastStaticRefine = now
	s.staticRefineTimer = nil
	s.staticRefineMu.Unlock()

	if s.capturer == nil || !s.capturer.IsRunning() {
		return
	}
	if kr, ok := s.capturer.(capture.KeyframeRequester); ok {
		_ = kr.RequestKeyframe()
	}
}

func (s *Server) stopStaticRefinement() {
	s.staticRefineMu.Lock()
	s.staticRefineClosed = true
	s.staticRefineSeq++
	if s.staticRefineTimer != nil {
		s.staticRefineTimer.Stop()
		s.staticRefineTimer = nil
	}
	s.staticRefineMu.Unlock()
}

func (s *Server) handleRoomStats(w http.ResponseWriter, r *http.Request) {
	roomID := r.PathValue("id")
	if _, err := s.manager.GetRoom(roomID); err != nil {
		writeManagerError(w, err)
		return
	}

	peers := make([]protocol.PeerQualityStats, 0)
	if s.rtc != nil {
		for _, st := range s.rtc.StatsForRoom(roomID) {
			peers = append(peers, s.viewerQualityStats(roomID, st))
		}
	}

	inBackend, inReady, inHint := input.ProbeInjector(s.injector)
	inBackend, inReady, inHint = s.signIn.health(r.Context(), inBackend, inReady, inHint)
	s.inputErrMu.RLock()
	lastErr := s.lastInputErr
	s.inputErrMu.RUnlock()

	writeJSON(w, http.StatusOK, protocol.RoomStatsResponse{
		RoomID:         roomID,
		Peers:          peers,
		PanicCount:     s.inputGuard.PanicCount(),
		InputBackend:   inBackend,
		InputReady:     inReady,
		InputHint:      inHint,
		InjectedEvents: s.inputInjected.Load(),
		LastInputError: lastErr,
	})
}

func (s *Server) sendControlToPeer(ctx context.Context, roomID, peerID string, msg protocol.ControlMessage) {
	if s.rtc == nil || roomID == "" || peerID == "" {
		return
	}
	raw, err := json.Marshal(msg)
	if err != nil {
		return
	}
	_ = s.rtc.SendToPeer(ctx, roomID, peerID, rtc.ChannelControl, raw)
}

func (s *Server) handleAndBroadcastAnnotation(ctx context.Context, roomID, senderPeerID string, ev protocol.AnnotationEvent) error {
	if err := ev.Validate(); err != nil {
		return err
	}
	actorID := canonicalActorID(senderPeerID)
	members := s.manager.approvedGrants(roomID)
	if members == nil {
		return nil
	}
	if _, approved := members[actorID]; !approved {
		return errors.New("only approved participants may annotate")
	}
	now := time.Now().UTC()
	ev.ActorID = actorID
	ev.ActorName = s.resolveParticipantDisplayName(roomID, actorID)
	ev.SentAt = now

	if s.overlay != nil {
		s.roomCtrlMu.RLock()
		st := s.roomCtrl[roomID]
		hostSharing := st == nil || st.activeSharerID == "" || st.activeSharerID == hostParticipantID
		s.roomCtrlMu.RUnlock()
		if hostSharing {
			s.overlay.ApplyAnnotation(ev)
		}
	}

	controlRaw, err := json.Marshal(protocol.ControlMessage{
		Kind:       "annotation",
		Annotation: &ev,
		SentAt:     now,
	})
	if err != nil {
		return err
	}
	payloadRaw, err := json.Marshal(ev)
	if err != nil {
		return err
	}
	wsEnv := protocol.SignalEnvelope{
		Version:  protocol.Version,
		Type:     protocol.SignalAnnotation,
		RoomID:   roomID,
		SenderID: actorID,
		SentAt:   now,
		Payload:  payloadRaw,
	}

	for id := range members {
		if id == actorID {
			continue
		}
		rtcTarget := rtcPeerIDForActor(id)
		if s.rtc != nil && s.rtc.SendToPeer(ctx, roomID, rtcTarget, rtc.ChannelControl, controlRaw) == nil {
			continue
		}
		s.hub.SendTo(roomID, id, wsEnv)
	}
	return nil
}

func (s *Server) releaseInjectorIfIdle(ctx context.Context) {
	if _, windows := s.secureDesktop.(secureAttentionSender); windows {
		s.refreshSecureDesktopLease()
	}
	if s.injector == nil {
		return
	}
	_ = s.injector.ReleaseAll(ctx)
	s.closeInjectorIfIdle()
}

func (s *Server) closeInjectorIfIdle() {
	if len(s.inputGuard.GrantedPeers()) == 0 {
		s.revokeSecureDesktop()
	}
	if s.injector == nil || len(s.inputGuard.GrantedPeers()) > 0 {
		return
	}
	if closer, ok := s.injector.(io.Closer); ok {
		_ = closer.Close()
	}
}

func toProtocolPeerStats(st rtc.QualityStats) protocol.PeerQualityStats {
	displayKbps := st.SendBitrateKbps
	if displayKbps <= 0 {
		displayKbps = st.BitrateKbps
	}
	return protocol.PeerQualityStats{
		PeerID:          st.PeerID,
		ICEState:        st.ICEState,
		CandidateType:   st.CandidateType,
		RTTMillis:       st.RTTMillis,
		PacketLossRatio: st.PacketLossRatio,
		BitrateKbps:     displayKbps,
		RelayedViaDERP:  st.RelayedViaDERP,
		QualityProfile:  st.QualityProfile,
		TargetFPS:       st.TargetFPS,
		ActiveCodec:     st.ActiveCodec,
		ActiveHDR:       st.ActiveHDR,
		OpenChannels:    st.OpenChannels,
	}
}

func mustJSON(v any) string {
	raw, err := json.Marshal(v)
	if err != nil {
		return "{}"
	}
	return string(raw)
}

func cameraAudienceLimit(audience []rtc.QualityStats) string {
	result := ""
	for _, peer := range audience {
		if peer.RTTMillis >= 250 || peer.PacketLossRatio >= 0.05 {
			return "poor"
		}
		if peer.RelayedViaDERP || peer.CandidateType == "relay" || peer.VideoBackpressured || peer.RTTMillis >= 120 || peer.PacketLossRatio >= 0.02 {
			result = "limited"
		}
	}
	return result
}
