package signaling

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/itsarvinddev/tailconnect/internal/clipboard"
	"github.com/itsarvinddev/tailconnect/internal/files"
	"github.com/itsarvinddev/tailconnect/internal/protocol"
)

func clipboardFileTestItem(path string) clipboard.Item {
	uriPath := filepath.ToSlash(path)
	if filepath.VolumeName(path) != "" {
		uriPath = "/" + uriPath
	}
	u := url.URL{Scheme: "file", Path: uriPath}
	return clipboard.Item{MIMEType: clipboard.FileReferenceMIME, Data: []byte(u.String() + "\r\n")}
}

func TestClipboardFileExportScopesNotificationsAndHTTPAccess(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	source := filepath.Join(root, "copied-document.txt")
	const contents = "copied document contents"
	if err := os.WriteFile(source, []byte(contents), 0600); err != nil {
		t.Fatal(err)
	}
	transfers, err := files.NewManager(filepath.Join(root, "staging"), 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	s := NewServer(ServerConfig{Manager: NewManager(ManagerConfig{HostName: "Host"}), Files: transfers})
	t.Cleanup(func() { _ = s.Close() })
	room, err := s.manager.CreateRoom(protocol.CreateRoomRequest{Title: "File export"})
	if err != nil {
		t.Fatal(err)
	}
	controller := approvedClipboardPeer(t, s, room, "Controller", true)
	observer := approvedClipboardPeer(t, s, room, "Observer", false)
	unrelated := approvedClipboardPeer(t, s, room, "Peer controller", false)
	s.roomCtrlMu.Lock()
	s.roomCtrl[room.ID] = &roomControlState{activeSharerID: observer.ID, peerGrants: map[string]map[string]bool{observer.ID: {unrelated.ID: true}}}
	s.roomCtrlMu.Unlock()
	if !s.canSyncClipboard(room.ID, unrelated.ID) {
		t.Fatal("unrelated peer-control fixture is not active")
	}
	clients := map[string]*wsClient{}
	for _, peer := range []protocol.Participant{controller, observer, unrelated} {
		client := newWSClient(room.ID, peer.ID, nil, nil)
		s.hub.register(client)
		clients[peer.ID] = client
		defer s.hub.unregister(client)
	}
	item := clipboardFileTestItem(source)
	s.exportClipboardFiles(context.Background(), item)
	list := transfers.ListTransfersForRoom(room.ID)
	if len(list) != 1 || !list[0].ClipboardExport || list[0].Status != files.StatusCompleted {
		t.Fatalf("export not staged: %+v", list)
	}
	transfer := list[0]
	select {
	case msg := <-clients[controller.ID].send:
		if msg.env == nil || msg.env.Type != protocol.SignalTransferUpdate || msg.env.SenderID != hostParticipantID || bytes.Contains(msg.env.Payload, []byte(source)) {
			t.Fatalf("invalid completed file notification: %+v", msg.env)
		}
		var record protocol.TransferRecord
		if err := json.Unmarshal(msg.env.Payload, &record); err != nil || record.Origin != protocol.TransferOriginClipboard {
			t.Fatalf("clipboard export notification lacks clipboard origin: %s", msg.env.Payload)
		}
	default:
		t.Fatal("controller did not receive download notification")
	}
	for _, peerID := range []string{observer.ID, unrelated.ID} {
		select {
		case msg := <-clients[peerID].send:
			t.Fatalf("unauthorized peer received export metadata: %+v", msg)
		default:
		}
	}
	request := func(peer protocol.Participant, download bool) *httptest.ResponseRecorder {
		path := "/api/rooms/" + room.ID + "/transfers"
		if download {
			path += "/" + transfer.ID + "/chunks"
		}
		path += "?token=" + url.QueryEscape(room.Token) + "&participant_id=" + url.QueryEscape(peer.ID)
		r := httptest.NewRequest(http.MethodGet, path, nil)
		r.RemoteAddr = "198.51.100.20:1234"
		out := httptest.NewRecorder()
		s.ServeHTTP(out, r)
		return out
	}
	assertHidden := func(peer protocol.Participant) {
		t.Helper()
		out := request(peer, false)
		if out.Code != http.StatusOK || strings.Contains(out.Body.String(), transfer.ID) || strings.Contains(out.Body.String(), "copied-document") {
			t.Fatalf("clipboard export metadata leaked: %d %s", out.Code, out.Body.String())
		}
		out = request(peer, true)
		if out.Code != http.StatusNotFound || strings.Contains(out.Body.String(), contents) {
			t.Fatalf("clipboard export bytes leaked: %d %s", out.Code, out.Body.String())
		}
	}
	for _, peer := range []protocol.Participant{observer, unrelated} {
		assertHidden(peer)
	}
	if out := request(controller, true); out.Code != http.StatusOK || out.Body.String() != contents {
		t.Fatalf("controller download failed: %d %s", out.Code, out.Body.String())
	}
	if out := request(controller, false); out.Code != http.StatusOK || !strings.Contains(out.Body.String(), transfer.ID) {
		t.Fatalf("controller cannot list export: %d %s", out.Code, out.Body.String())
	}
	s.exportClipboardFiles(context.Background(), item)
	if len(transfers.ListTransfersForRoom(room.ID)) != 1 {
		t.Fatal("unchanged clipboard source was exported twice")
	}
	if _, err := s.manager.SetParticipantInputGrant(room.ID, controller.ID, false); err != nil {
		t.Fatal(err)
	}
	s.inputGuard.Revoke(controller.ID)
	assertHidden(controller)
	if err := os.WriteFile(source, []byte("changed after revoke"), 0600); err != nil {
		t.Fatal(err)
	}
	s.exportClipboardFiles(context.Background(), item)
	if len(transfers.ListTransfersForRoom(room.ID)) != 1 {
		t.Fatal("clipboard source exported without a host control relationship")
	}
	encoded, _ := json.Marshal(toProtocolTransfer(transfer))
	if bytes.Contains(encoded, []byte(root)) {
		t.Fatalf("absolute local source/staging path leaked: %s", encoded)
	}
}

func TestClipboardFileExportBusySensitiveAndInvalidItems(t *testing.T) {
	transfers, err := files.NewManager(t.TempDir(), 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	s := NewServer(ServerConfig{Files: transfers})
	defer s.Close()
	s.clipboardExportMu.Lock()
	s.exportClipboardFiles(context.Background(), clipboard.Item{MIMEType: clipboard.FileReferenceMIME, Data: []byte("file:///missing")})
	s.clipboardExportMu.Unlock()
	for _, item := range []clipboard.Item{
		{MIMEType: clipboard.FileReferenceMIME, Data: []byte("file:///missing"), Sensitive: true},
		{MIMEType: "text/plain", Data: []byte("file:///etc/passwd")},
		{MIMEType: clipboard.FileReferenceMIME, Data: []byte("file://remote/server/file")},
	} {
		s.exportClipboardFiles(context.Background(), item)
	}
	if len(transfers.ListTransfers()) != 0 {
		t.Fatal("invalid/local-only clipboard marker created transfers")
	}
}

func TestClipboardFileHistoryExcludesFutureControllersAndUnassignedImports(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	source := filepath.Join(root, "previously-copied-secret.txt")
	if err := os.WriteFile(source, []byte("private file contents"), 0600); err != nil {
		t.Fatal(err)
	}
	manager, err := files.NewManager(filepath.Join(root, "staging"), 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	s := NewServer(ServerConfig{Files: manager})
	t.Cleanup(func() { _ = s.Close() })
	room, err := s.manager.CreateRoom(protocol.CreateRoomRequest{Title: "Private files"})
	if err != nil {
		t.Fatal(err)
	}
	original := approvedClipboardPeer(t, s, room, "Original controller", true)
	originalClient := newWSClient(room.ID, original.ID, nil, nil)
	s.hub.register(originalClient)
	defer s.hub.unregister(originalClient)
	s.exportClipboardFiles(context.Background(), clipboardFileTestItem(source))
	transfers := manager.ListTransfersForRoom(room.ID)
	if len(transfers) != 1 {
		t.Fatalf("expected one export: %+v", transfers)
	}
	transfer := transfers[0]
	select {
	case <-originalClient.send:
	default:
		t.Fatal("initial controller did not receive export")
	}
	future := approvedClipboardPeer(t, s, room, "Future controller", true)
	futureClient := newWSClient(room.ID, future.ID, nil, nil)
	s.hub.register(futureClient)
	defer s.hub.unregister(futureClient)
	get := func(peer protocol.Participant, id string) *httptest.ResponseRecorder {
		path := "/api/rooms/" + room.ID + "/transfers"
		if id != "" {
			path += "/" + id + "/chunks"
		}
		path += "?token=" + url.QueryEscape(room.Token) + "&participant_id=" + url.QueryEscape(peer.ID)
		r := httptest.NewRequest(http.MethodGet, path, nil)
		r.RemoteAddr = "198.51.100.20:1234"
		out := httptest.NewRecorder()
		s.ServeHTTP(out, r)
		return out
	}
	if out := get(future, ""); out.Code != http.StatusOK || strings.Contains(out.Body.String(), transfer.ID) || strings.Contains(out.Body.String(), transfer.SafeFileName) {
		t.Fatalf("future controller learned past file: %d %s", out.Code, out.Body.String())
	}
	if out := get(future, transfer.ID); out.Code != http.StatusNotFound {
		t.Fatalf("future controller downloaded past file: %d %s", out.Code, out.Body.String())
	}
	if out := get(original, transfer.ID); out.Code != http.StatusOK {
		t.Fatalf("original audience lost access: %d %s", out.Code, out.Body.String())
	}
	unassigned, err := manager.ImportLocalFile(context.Background(), room.ID, "Host", source)
	if err != nil {
		t.Fatal(err)
	}
	for _, peer := range []protocol.Participant{original, future} {
		if out := get(peer, ""); strings.Contains(out.Body.String(), unassigned.ID) {
			t.Fatalf("unassigned import was listed: %s", out.Body.String())
		}
		if out := get(peer, unassigned.ID); out.Code != http.StatusNotFound {
			t.Fatalf("unassigned import downloadable: %d", out.Code)
		}
	}
	cancelled, err := manager.Cancel(transfer.ID)
	if err != nil {
		t.Fatal(err)
	}
	s.broadcastTransferUpdate(context.Background(), cancelled)
	select {
	case msg := <-futureClient.send:
		t.Fatalf("future controller received cancellation metadata: %+v", msg.env)
	default:
	}
	select {
	case msg := <-originalClient.send:
		if msg.env == nil || !bytes.Contains(msg.env.Payload, []byte("cancelled")) {
			t.Fatalf("original audience got wrong event: %+v", msg.env)
		}
	default:
		t.Fatal("original audience missed cancellation")
	}
}

func TestOrdinaryTransfersCarryNoClipboardOrigin(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	transfers, err := files.NewManager(filepath.Join(root, "staging"), 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	ordinary, err := transfers.CreateOffer(files.Offer{
		RoomID: "room", SenderPeerID: "peer", SenderName: "Viewer",
		FileName: "notes.txt", SizeBytes: 4, MIMEType: "text/plain",
	})
	if err != nil {
		t.Fatal(err)
	}
	encoded, err := json.Marshal(toProtocolTransfer(ordinary))
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(encoded, []byte(`"origin"`)) {
		t.Fatalf("ordinary transfer carries an origin: %s", encoded)
	}

	source := filepath.Join(root, "copied.txt")
	if err := os.WriteFile(source, []byte("data"), 0o600); err != nil {
		t.Fatal(err)
	}
	imported, err := transfers.ImportLocalFile(context.Background(), "room", "Host", source)
	if err != nil {
		t.Fatal(err)
	}
	if got := toProtocolTransfer(imported).Origin; got != protocol.TransferOriginClipboard {
		t.Fatalf("clipboard import origin = %q", got)
	}
}

type orderCheckClipboardFileWriter struct {
	s       *Server
	checked bool
	marked  bool
}

func (w *orderCheckClipboardFileWriter) WriteFiles(_ context.Context, paths []string) error {
	w.checked = true
	w.marked = true
	for _, p := range paths {
		if !w.s.isRecentlyDeliveredClipboardPath(p) {
			w.marked = false
		}
	}
	return nil
}

func TestClipboardFileExportStateMarshalsNoPrivateFields(t *testing.T) {
	p := filepath.Join(t.TempDir(), "secret.txt")
	if err := os.WriteFile(p, []byte("secret"), 0o600); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	info, err := os.Stat(p)
	if err != nil {
		t.Fatalf("Stat: %v", err)
	}
	raw, err := json.Marshal(clipboardFileExportState{
		referenceHash: "hash123",
		source:        info,
		transferID:    "tr_secret",
	})
	if err != nil {
		t.Fatalf("json.Marshal: %v", err)
	}
	if string(raw) != "{}" {
		t.Fatalf("clipboardFileExportState marshaled private fields: %s", raw)
	}
}

func TestWriteDeliveredClipboardFilesMarksBeforeWriting(t *testing.T) {
	s := NewServer(ServerConfig{})
	t.Cleanup(func() { _ = s.Close() })
	writer := &orderCheckClipboardFileWriter{s: s}
	target := filepath.Join(t.TempDir(), "delivered.txt")
	if err := s.writeDeliveredClipboardFiles(context.Background(), writer, []string{target}); err != nil {
		t.Fatalf("writeDeliveredClipboardFiles: %v", err)
	}
	if !writer.checked || !writer.marked {
		t.Fatalf("expected delivered path to be marked before WriteFiles (checked=%v marked=%v)", writer.checked, writer.marked)
	}
}
