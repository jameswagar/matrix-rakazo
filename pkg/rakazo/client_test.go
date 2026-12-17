package rakazo

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

type call struct {
	Path  string
	Input json.RawMessage
	Auth  string
	Space string
}

func server(t *testing.T, handle func(c call) (int, any)) (*Client, *[]call) {
	t.Helper()
	var calls []call
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		var env struct {
			JSON json.RawMessage `json:"json"`
		}
		if err := json.Unmarshal(body, &env); err != nil {
			t.Errorf("request is not an oRPC envelope: %s", body)
		}
		c := call{Path: r.URL.Path, Input: env.JSON, Auth: r.Header.Get("Authorization"), Space: r.Header.Get("x-rakazo-space-id")}
		calls = append(calls, c)
		status, out := handle(c)
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(map[string]any{"json": out})
	}))
	t.Cleanup(srv.Close)
	client, err := New(srv.URL+"/", "secret-token", "space-1")
	if err != nil {
		t.Fatal(err)
	}
	return client, &calls
}

// Regression for rakazo-drawbridge#39: spaces.list rejects a null input with
// HTTP 400 and requires an object.
func TestCurrentSpaceSendsAnObject(t *testing.T) {
	client, calls := server(t, func(c call) (int, any) {
		if string(c.Input) != "{}" {
			return 400, map[string]any{"message": "expected object"}
		}
		return 200, map[string]any{"current": map[string]any{"id": "space-1", "name": "Personal"}}
	})
	space, err := client.CurrentSpace(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if space.ID != "space-1" || space.Name != "Personal" {
		t.Fatalf("space %+v", space)
	}
	c := (*calls)[0]
	if c.Path != "/rpc/spaces/list" || c.Auth != "Bearer secret-token" || c.Space != "space-1" {
		t.Fatalf("request %+v", c)
	}
}

func TestStatusCodesMapToTypedErrors(t *testing.T) {
	for status, check := range map[int]func(error) bool{
		401: func(err error) bool { return errors.Is(err, ErrUnauthorized) },
		404: IsRejected,
		400: IsRejected,
		413: IsRejected,
		500: func(err error) bool { return err != nil && !IsRejected(err) },
	} {
		client, _ := server(t, func(call) (int, any) { return status, nil })
		_, err := client.Bots(context.Background())
		if !check(err) {
			t.Errorf("HTTP %d mapped to %v", status, err)
		}
	}
}

func TestMeValidatesItsContract(t *testing.T) {
	client, _ := server(t, func(call) (int, any) {
		return 200, map[string]any{"userId": "u1", "spaceId": "space-1", "avatarStyle": "sparkly"}
	})
	if _, err := client.Me(context.Background()); err == nil {
		t.Fatal("unknown avatar style accepted")
	}
	client, _ = server(t, func(call) (int, any) {
		return 200, map[string]any{"userId": "u1", "spaceId": "space-1", "avatarStyle": "organic", "maxUploadSizeBytes": 5}
	})
	me, err := client.Me(context.Background())
	if err != nil || me.UserID != "u1" || *me.MaxUploadSizeBytes != 5 {
		t.Fatalf("me %+v %v", me, err)
	}
}

func msgs(seqs ...int64) []map[string]any {
	var out []map[string]any
	for _, s := range seqs {
		out = append(out, map[string]any{"id": "m" + string(rune('a'+s)), "seq": s, "role": "bot", "blocks": []any{}})
	}
	return out
}

// After pages backwards until it reaches the cursor and returns only newer
// messages, oldest first.
func TestAfterPagesBackToTheCursor(t *testing.T) {
	client, calls := server(t, func(c call) (int, any) {
		var in struct {
			Before *int64 `json:"before"`
		}
		_ = json.Unmarshal(c.Input, &in)
		switch {
		case in.Before == nil:
			return 200, map[string]any{"messages": msgs(8, 9, 10), "olderCursor": 8}
		case *in.Before == 8:
			return 200, map[string]any{"messages": msgs(5, 6, 7), "olderCursor": 5}
		}
		return 500, nil
	})
	got, err := client.After(context.Background(), "bot", 6)
	if err != nil {
		t.Fatal(err)
	}
	var seqs []int64
	for _, m := range got {
		seqs = append(seqs, m.Seq)
	}
	if len(seqs) != 4 || seqs[0] != 7 || seqs[3] != 10 {
		t.Fatalf("seqs %v", seqs)
	}
	if len(*calls) != 2 {
		t.Fatalf("calls %d", len(*calls))
	}
}

func TestHistoryFailsClosedWhenPaginationDoesNotProgress(t *testing.T) {
	client, _ := server(t, func(call) (int, any) {
		return 200, map[string]any{"messages": msgs(9), "olderCursor": 12}
	})
	if _, err := client.HistoryPage(context.Background(), "bot", 10); err == nil {
		t.Fatal("non-progressing cursor accepted")
	}
	client, _ = server(t, func(call) (int, any) {
		return 200, map[string]any{"messages": msgs(10, 11)}
	})
	if _, err := client.HistoryPage(context.Background(), "bot", 10); err == nil {
		t.Fatal("message at or after the boundary accepted")
	}
}

func TestSendCarriesNonceRepliesAndArtifacts(t *testing.T) {
	client, calls := server(t, func(call) (int, any) {
		return 200, map[string]any{"seq": 42, "runId": nil, "runIds": nil}
	})
	receipt, err := client.Send(context.Background(), SendInput{Bot: "b", Text: "hi", ReplyTo: "m1", Nonce: "n1"})
	if err != nil {
		t.Fatal(err)
	}
	if receipt.Seq != 42 || len(receipt.Runs()) != 0 {
		t.Fatalf("relay-only receipt %+v", receipt)
	}
	var in map[string]any
	_ = json.Unmarshal((*calls)[0].Input, &in)
	if in["clientNonce"] != "n1" || in["replyToMessageId"] != "m1" || in["artifactIds"] == nil {
		t.Fatalf("input %v", in)
	}
	if _, err = client.Send(context.Background(), SendInput{Bot: "b", Nonce: strings.Repeat("x", 201)}); err == nil {
		t.Fatal("oversized nonce accepted")
	}
}

func TestReceiptRunsAreDeduplicated(t *testing.T) {
	run := "r1"
	r := SendReceipt{RunID: &run, RunIDs: []string{"r1", "r2", ""}}
	if got := r.Runs(); len(got) != 2 || got[0] != "r1" || got[1] != "r2" {
		t.Fatalf("runs %v", got)
	}
}

func TestArtifactValidatesSizeAndMetadata(t *testing.T) {
	data := []byte("hello")
	good := map[string]any{"name": "dir/notes.txt", "mimeType": "Text/Plain; charset=utf-8", "contentBase64": base64.StdEncoding.EncodeToString(data), "size": 5}
	client, _ := server(t, func(call) (int, any) { return 200, good })
	media, err := client.Artifact(context.Background(), "b", "a1")
	if err != nil {
		t.Fatal(err)
	}
	if media.Name != "notes.txt" || media.MIME != "text/plain" || string(media.Data) != "hello" {
		t.Fatalf("media %+v", media)
	}
	bad := map[string]any{"name": "x", "mimeType": "text/plain", "contentBase64": base64.StdEncoding.EncodeToString(data), "size": 6}
	client, _ = server(t, func(call) (int, any) { return 200, bad })
	if _, err = client.Artifact(context.Background(), "b", "a1"); err == nil {
		t.Fatal("size mismatch accepted")
	}
}

func TestFilenameAndMIMEValidation(t *testing.T) {
	for _, bad := range []string{"", ".", "..", "a/", "bad\x00name", strings.Repeat("a", 256)} {
		if _, err := Filename(bad); err == nil {
			t.Errorf("filename %q accepted", bad)
		}
	}
	for _, bad := range []string{"text", "/plain", "text/", "text/pl ain", "a/b/c"} {
		if _, err := MIMEType(bad); err == nil {
			t.Errorf("mime %q accepted", bad)
		}
	}
}

func TestSnapshotBusy(t *testing.T) {
	for status, busy := range map[string]bool{"running": true, "queued": true, "completed": false, "waiting_input": false, "failed": false} {
		s := Snapshot{Run: &Run{Status: status}}
		if s.Busy() != busy {
			t.Errorf("status %s busy=%v", status, s.Busy())
		}
	}
	s := Snapshot{ActiveRuns: []Run{{Status: "completed"}, {Status: "running"}}}
	if !s.Busy() {
		t.Error("active run ignored")
	}
}

func TestTextJoinsOnlyVisibleBlocks(t *testing.T) {
	var m Message
	_ = json.Unmarshal([]byte(`{"id":"m","seq":1,"role":"bot","blocks":[
		{"kind":"text","text":"Hello"},{"kind":"tool","text":"secret tool output"},
		{"kind":"reasoning","text":"thinking"},{"kind":"ask","text":"Continue?"},
		{"kind":"image","artifactId":"a1"},{"kind":"file","artifactId":"a2"}]}`), &m)
	if m.Text() != "Hello\n\nContinue?" {
		t.Fatalf("text %q", m.Text())
	}
	if ids := m.ArtifactIDs(); len(ids) != 2 || ids[0] != "a1" {
		t.Fatalf("artifacts %v", ids)
	}
}
