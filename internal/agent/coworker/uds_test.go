package coworker

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/66Ronghua99/Hydra/internal/protocol"
)

func newUDSHTTPClient(sockPath string) *http.Client {
	return &http.Client{
		Timeout: 5 * time.Second,
		Transport: &http.Transport{
			DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
				var d net.Dialer
				return d.DialContext(ctx, "unix", sockPath)
			},
		},
	}
}

func doUDSPost(t *testing.T, client *http.Client, path string, headers map[string]string, body any) (int, map[string]any) {
	t.Helper()
	var buf bytes.Buffer
	if body != nil {
		if err := json.NewEncoder(&buf).Encode(body); err != nil {
			t.Fatalf("encode body: %v", err)
		}
	}
	req, err := http.NewRequest(http.MethodPost, "http://unix"+path, &buf)
	if err != nil {
		t.Fatalf("new request: %v", err)
	}
	req.Header.Set("Content-Type", "application/json")
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("POST %s failed: %v", path, err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	var out map[string]any
	_ = json.Unmarshal(raw, &out)
	return resp.StatusCode, out
}

func TestUDSServerPermissionsAndNonSocketRefusal(t *testing.T) {
	tmp := t.TempDir()
	st, err := OpenStore(filepath.Join(tmp, "coworkers.db"))
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	defer st.Close()
	roster := NewRoster(tmp, st, nil)
	mgr, err := NewManager(ManagerConfig{
		GlobalDir: tmp,
		Store:     st,
		Roster:    roster,
	})
	if err != nil {
		t.Fatalf("NewManager: %v", err)
	}
	defer mgr.Shutdown()

	// Refuse overwriting a regular file at sockPath.
	regularFile := filepath.Join(tmp, "not-a-socket.sock")
	if err := os.WriteFile(regularFile, []byte("precious"), 0o600); err != nil {
		t.Fatalf("write regular file: %v", err)
	}
	badSrv := NewUDSServer(regularFile, mgr)
	if err := badSrv.Start(context.Background()); err == nil || !strings.Contains(err.Error(), "refusing to overwrite non-socket") {
		t.Fatalf("expected non-socket refusal error, got %v", err)
	}

	// Normal startup enforces 0700 dir and 0600 socket.
	// Use a short /tmp dir to stay under macOS's 104-byte Unix sun_path limit.
	sockBase, err := os.MkdirTemp("/tmp", "hcw-*")
	if err != nil {
		t.Fatalf("MkdirTemp: %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(sockBase) })
	sockDir := filepath.Join(sockBase, "run")
	sockPath := filepath.Join(sockDir, "coworker.sock")
	srv := NewUDSServer(sockPath, mgr)
	if err := srv.Start(context.Background()); err != nil {
		t.Fatalf("UDSServer.Start: %v", err)
	}
	defer srv.Close()

	dirInfo, err := os.Stat(sockDir)
	if err != nil {
		t.Fatalf("stat sock dir: %v", err)
	}
	if dirInfo.Mode().Perm() != 0o700 {
		t.Fatalf("expected 0700 dir mode, got %o", dirInfo.Mode().Perm())
	}
	sockInfo, err := os.Lstat(sockPath)
	if err != nil {
		t.Fatalf("lstat sock: %v", err)
	}
	if sockInfo.Mode()&os.ModeSocket == 0 {
		t.Fatalf("expected unix socket mode, got %v", sockInfo.Mode())
	}
	if sockInfo.Mode().Perm() != 0o600 {
		t.Fatalf("expected 0600 socket mode, got %o", sockInfo.Mode().Perm())
	}
}

func TestUDSAuthenticationAntiSpoofingAndEndpoints(t *testing.T) {
	tmp := t.TempDir()
	st, err := OpenStore(filepath.Join(tmp, "coworkers.db"))
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	defer st.Close()
	roster := NewRoster(tmp, st, nil)

	for _, id := range []string{"lead", "dev", "outsider"} {
		if _, err := roster.Create(protocol.CreateCoworkerRequest{
			ID:      id,
			Name:    strings.ToUpper(id),
			Runtime: protocol.CoworkerRuntimeSpec{CLI: "codex"},
			SoulMD:  "# " + id,
		}); err != nil {
			t.Fatalf("roster.Create(%s): %v", id, err)
		}
	}

	var ownerNotifs []string
	mgr, err := NewManager(ManagerConfig{
		MachineID: "mac-1",
		GlobalDir: tmp,
		Store:     st,
		Roster:    roster,
		OnNotifyOwner: func(roomID, title, body string) {
			ownerNotifs = append(ownerNotifs, roomID+":"+title)
		},
	})
	if err != nil {
		t.Fatalf("NewManager: %v", err)
	}
	defer mgr.Shutdown()

	roomA, err := st.CreateWorkroom(CreateWorkroomInput{
		ID:             "rm-a",
		Title:          "Room A",
		LeadCoworkerID: "lead",
		Members: []protocol.WorkroomMember{
			{CoworkerID: "lead", DisplayName: "Lead"},
			{CoworkerID: "dev", DisplayName: "Dev"},
		},
	})
	if err != nil {
		t.Fatalf("CreateWorkroom A: %v", err)
	}
	roomB, err := st.CreateWorkroom(CreateWorkroomInput{
		ID:    "rm-b",
		Title: "Room B",
		Members: []protocol.WorkroomMember{
			{CoworkerID: "outsider", DisplayName: "Outsider"},
		},
	})
	if err != nil {
		t.Fatalf("CreateWorkroom B: %v", err)
	}

	tokA, _ := st.GetWorkroomToken(roomA.ID)
	tokB, _ := st.GetWorkroomToken(roomB.ID)

	sockBase, err := os.MkdirTemp("/tmp", "hcw-*")
	if err != nil {
		t.Fatalf("MkdirTemp: %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(sockBase) })
	sockPath := filepath.Join(sockBase, "cw.sock")
	srv := NewUDSServer(sockPath, mgr)
	if err := srv.Start(context.Background()); err != nil {
		t.Fatalf("UDSServer.Start: %v", err)
	}
	defer srv.Close()

	client := newUDSHTTPClient(sockPath)

	// 1. Missing headers -> 401.
	code, _ := doUDSPost(t, client, "/v1/coworker/idle", nil, map[string]any{})
	if code != http.StatusUnauthorized {
		t.Fatalf("expected 401 on missing headers, got %d", code)
	}

	// 2. Wrong token -> 401.
	code, _ = doUDSPost(t, client, "/v1/coworker/idle", map[string]string{
		HeaderRoomToken:  "deadbeef",
		HeaderRoomID:     roomA.ID,
		HeaderCoworkerID: "lead",
	}, map[string]any{})
	if code != http.StatusUnauthorized {
		t.Fatalf("expected 401 on wrong token, got %d", code)
	}

	// 3. Cross-room token spoofing (Room B token claiming Room A) -> 401.
	code, _ = doUDSPost(t, client, "/v1/coworker/idle", map[string]string{
		HeaderRoomToken:  tokB,
		HeaderRoomID:     roomA.ID,
		HeaderCoworkerID: "lead",
	}, map[string]any{})
	if code != http.StatusUnauthorized {
		t.Fatalf("expected 401 on cross-room token spoof, got %d", code)
	}

	// 4. Non-member coworker spoofing -> 403.
	code, _ = doUDSPost(t, client, "/v1/coworker/idle", map[string]string{
		HeaderRoomToken:  tokA,
		HeaderRoomID:     roomA.ID,
		HeaderCoworkerID: "outsider",
	}, map[string]any{})
	if code != http.StatusForbidden {
		t.Fatalf("expected 403 on non-member coworker spoof, got %d", code)
	}

	leadHeaders := map[string]string{
		HeaderRoomToken:  tokA,
		HeaderRoomID:     roomA.ID,
		HeaderCoworkerID: "lead",
	}
	devHeaders := map[string]string{
		HeaderRoomToken:  tokA,
		HeaderRoomID:     roomA.ID,
		HeaderCoworkerID: "dev",
	}

	// 5. Post an Owner message to lead so lead has 1 unread, then lead sends to dev -> piggyback shows unread_count=1!
	if _, _, err := mgr.PostMessage(context.Background(), PostMessageInput{
		RoomID:     roomA.ID,
		SenderType: SenderTypeOwner,
		SenderID:   "owner",
		Recipients: []string{"lead"},
		BodyMD:     "Kick off task",
	}); err != nil {
		t.Fatalf("PostMessage: %v", err)
	}

	code, sendResp := doUDSPost(t, client, "/v1/coworker/send", leadHeaders, map[string]any{
		"to":   []string{"@dev"},
		"kind": "handoff",
		"body": "Please build the UDS tests",
	})
	if code != http.StatusOK {
		t.Fatalf("send failed: status=%d body=%+v", code, sendResp)
	}
	if int(sendResp["unread_count"].(float64)) != 1 {
		t.Fatalf("expected piggyback unread_count=1, got %+v", sendResp)
	}
	previews, ok := sendResp["unread_preview"].([]any)
	if !ok || len(previews) != 1 {
		t.Fatalf("expected 1 unread_preview item, got %+v", sendResp["unread_preview"])
	}

	// 6. Dev peeks inbox (watermark does NOT advance), then reads inbox (watermark advances).
	code, peekResp := doUDSPost(t, client, "/v1/coworker/inbox", devHeaders, map[string]any{"peek": true})
	if code != http.StatusOK {
		t.Fatalf("inbox peek failed: %d %+v", code, peekResp)
	}
	if int64(peekResp["last_read_msg_id"].(float64)) != 0 {
		t.Fatalf("peek must not advance watermark, got %+v", peekResp)
	}
	msgs := peekResp["messages"].([]any)
	if len(msgs) != 1 {
		t.Fatalf("expected 1 unread message for dev, got %d", len(msgs))
	}

	code, readResp := doUDSPost(t, client, "/v1/coworker/inbox", devHeaders, map[string]any{"peek": false})
	if code != http.StatusOK {
		t.Fatalf("inbox read failed: %d %+v", code, readResp)
	}
	if int64(readResp["last_read_msg_id"].(float64)) == 0 {
		t.Fatalf("expected watermark to advance on non-peek inbox, got %+v", readResp)
	}
	code, emptyResp := doUDSPost(t, client, "/v1/coworker/inbox", devHeaders, map[string]any{})
	if code != http.StatusOK || len(emptyResp["messages"].([]any)) != 0 {
		t.Fatalf("expected empty inbox after read, got %d %+v", code, emptyResp)
	}

	// 7. Memory append & show.
	code, memResp := doUDSPost(t, client, "/v1/coworker/memory", devHeaders, map[string]any{
		"action": "append",
		"entry":  "- Prefer table-driven Go tests",
	})
	if code != http.StatusOK || !strings.Contains(memResp["memory_md"].(string), "Prefer table-driven Go tests") {
		t.Fatalf("memory append failed: %d %+v", code, memResp)
	}
	code, showResp := doUDSPost(t, client, "/v1/coworker/memory", devHeaders, map[string]any{"action": "show"})
	if code != http.StatusOK || !strings.Contains(showResp["memory_md"].(string), "Prefer table-driven Go tests") {
		t.Fatalf("memory show failed: %d %+v", code, showResp)
	}

	// 8. Refresh endpoint posts context_refresh marker.
	code, _ = doUDSPost(t, client, "/v1/coworker/refresh", devHeaders, map[string]any{
		"summary":         "Context rotated after milestone 1",
		"continue_prompt": "Resume milestone 2",
	})
	if code != http.StatusOK {
		t.Fatalf("refresh failed: %d", code)
	}

	// 9. Complete endpoint rejects non-lead in multi-member room (403) and succeeds for Lead (200).
	code, _ = doUDSPost(t, client, "/v1/coworker/complete", devHeaders, map[string]any{
		"summary": "Unauthorized completion attempt",
	})
	if code != http.StatusForbidden {
		t.Fatalf("expected 403 for non-lead complete, got %d", code)
	}

	code, compResp := doUDSPost(t, client, "/v1/coworker/complete", leadHeaders, map[string]any{
		"summary": "All acceptance criteria verified.",
	})
	if code != http.StatusOK {
		t.Fatalf("lead complete failed: %d %+v", code, compResp)
	}
	updatedRoom, err := st.GetWorkroom(roomA.ID)
	if err != nil {
		t.Fatalf("GetWorkroom: %v", err)
	}
	if updatedRoom.Status != WorkroomStatusCompleted || !updatedRoom.NeedsOwnerAttention || updatedRoom.CompletionSummary != "All acceptance criteria verified." {
		t.Fatalf("unexpected completed workroom: %+v", updatedRoom)
	}
	if len(ownerNotifs) == 0 {
		t.Fatalf("expected Owner notification on workroom completion")
	}

	// 10. Solo member in 1-member room IS allowed to complete.
	soloHeaders := map[string]string{
		HeaderRoomToken:  tokB,
		HeaderRoomID:     roomB.ID,
		HeaderCoworkerID: "outsider",
	}
	code, _ = doUDSPost(t, client, "/v1/coworker/complete", soloHeaders, map[string]any{
		"summary": "Solo room done.",
	})
	if code != http.StatusOK {
		t.Fatalf("expected 200 for solo member complete, got %d", code)
	}
}
