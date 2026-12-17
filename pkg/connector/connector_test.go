package connector

import (
	"encoding/json"
	"strings"
	"testing"

	"maunium.net/go/mautrix/event"
	"maunium.net/go/mautrix/id"

	"github.com/jameswagar/matrix-rakazo/pkg/rakazo"
)

func str(s string) *string { return &s }

func bot(id, name string, parent, spawn *string, archived bool) rakazo.Bot {
	b := rakazo.Bot{ID: id, Name: name, ParentBotID: parent, SpawnKey: spawn}
	if archived {
		b.ArchivedAt = str("2026-01-01T00:00:00Z")
	}
	return b
}

func ids(bots []rakazo.Bot) []string {
	var out []string
	for _, b := range bots {
		out = append(out, b.ID)
	}
	return out
}

func eq(a, b []string) bool { return strings.Join(a, ",") == strings.Join(b, ",") }

// Ported from rakazo-drawbridge's selection tests.
func TestFleetSelectsOnlyOrchestratorAndChildren(t *testing.T) {
	bots := []rakazo.Bot{
		bot("orch", "Fleet Orchestrator", nil, str("fleet-orch-v1"), false),
		bot("pm-fpl", "PM · FPL", str("orch"), nil, false),
		bot("pm-rakazo", "PM · Rakazo", str("orch"), nil, false),
		bot("unrelated", "Chief", nil, nil, false),
		bot("old-pm", "PM · Old", str("orch"), nil, true),
	}
	got := ids(selectBots(bots, AgentSelection{Fleet: true}))
	if !eq(got, []string{"orch", "pm-fpl", "pm-rakazo"}) {
		t.Fatalf("got %v", got)
	}
}

func TestNamesAndIDsAreAddedWithoutDuplicates(t *testing.T) {
	bots := []rakazo.Bot{
		bot("orch", "Fleet Orchestrator", nil, str("fleet-orch-v1"), false),
		bot("extra", "Extra", nil, nil, false),
		bot("named", "Chief", nil, nil, false),
	}
	got := ids(selectBots(bots, AgentSelection{Fleet: true, IDs: []string{"extra", "missing", "orch"}, Names: []string{"chief"}}))
	if !eq(got, []string{"orch", "named", "extra"}) {
		t.Fatalf("got %v", got)
	}
}

func TestExplicitSelectionNeverExposesOtherAgents(t *testing.T) {
	bots := []rakazo.Bot{bot("a", "A", nil, nil, false), bot("b", "B", nil, nil, false)}
	if got := ids(selectBots(bots, AgentSelection{IDs: []string{"b"}})); !eq(got, []string{"b"}) {
		t.Fatalf("got %v", got)
	}
	if got := selectBots(bots, AgentSelection{}); len(got) != 0 {
		t.Fatalf("empty selection exposed %v", ids(got))
	}
}

func TestAllSelectsActiveAgentsOnly(t *testing.T) {
	bots := []rakazo.Bot{bot("a", "A", nil, nil, false), bot("b", "B", nil, nil, true)}
	if got := ids(selectBots(bots, AgentSelection{All: true})); !eq(got, []string{"a"}) {
		t.Fatalf("got %v", got)
	}
}

func message(t *testing.T, raw string) *rakazo.Message {
	t.Helper()
	var m rakazo.Message
	if err := json.Unmarshal([]byte(raw), &m); err != nil {
		t.Fatal(err)
	}
	return &m
}

func TestRakazoReactionsAreDetected(t *testing.T) {
	m := message(t, `{"id":"r","seq":3,"role":"user","replyToMessageId":"m1","blocks":[{"kind":"text","text":"👍\ufe0f"}]}`)
	emoji, target, ok := reactionOf(m)
	if !ok || emoji != "👍" || target != "m1" {
		t.Fatalf("reaction %q %q %v", emoji, target, ok)
	}
	for _, raw := range []string{
		`{"id":"r","seq":3,"role":"bot","replyToMessageId":"m1","blocks":[{"kind":"text","text":"👍"}]}`,
		`{"id":"r","seq":3,"role":"user","blocks":[{"kind":"text","text":"👍"}]}`,
		`{"id":"r","seq":3,"role":"user","replyToMessageId":"m1","blocks":[{"kind":"text","text":"🦀"}]}`,
		`{"id":"r","seq":3,"role":"user","replyToMessageId":"m1","blocks":[{"kind":"text","text":"👍 thanks"}]}`,
		`{"id":"r","seq":3,"role":"user","replyToMessageId":"m1","blocks":[{"kind":"text","text":"👍"},{"kind":"image","artifactId":"a"}]}`,
	} {
		if _, _, ok := reactionOf(message(t, raw)); ok {
			t.Errorf("treated as reaction: %s", raw)
		}
	}
}

func TestMarkdownRendersSafely(t *testing.T) {
	c := renderMarkdown("**bold** <script>alert(1)</script> ![chart](https://example.com/c.png)")
	if c.Body != "**bold** <script>alert(1)</script> ![chart](https://example.com/c.png)" {
		t.Fatalf("body must keep the original Markdown: %q", c.Body)
	}
	if !strings.Contains(c.FormattedBody, "<strong>bold</strong>") {
		t.Fatalf("no formatting: %s", c.FormattedBody)
	}
	if strings.Contains(c.FormattedBody, "<script>") || strings.Contains(c.FormattedBody, "<img") {
		t.Fatalf("unsafe HTML survived: %s", c.FormattedBody)
	}
	if !strings.Contains(c.FormattedBody, `<a href="https://example.com/c.png">chart</a>`) {
		t.Fatalf("image not converted to a link: %s", c.FormattedBody)
	}
}

func TestLongMessagesSplitWithinTheBudgetAndKeepFences(t *testing.T) {
	var b strings.Builder
	b.WriteString("Intro\n\n```go\n")
	for b.Len() < 150_000 {
		b.WriteString("fmt.Println(\"a fairly long line of code to fill the budget\")\n")
	}
	b.WriteString("```\n\nOutro\n")
	text := b.String()
	chunks := markdownChunks(text)
	if len(chunks) < 3 {
		t.Fatalf("expected a split, got %d chunk(s)", len(chunks))
	}
	var joined strings.Builder
	for i, c := range chunks {
		if size := contentSize(c); size > contentLimit {
			t.Fatalf("chunk %d is %d bytes", i, size)
		}
		joined.WriteString(c.Body)
		if i > 0 && i < len(chunks)-1 && !strings.Contains(c.FormattedBody, "<pre>") {
			t.Fatalf("chunk %d lost its code fence: %.80s", i, c.FormattedBody)
		}
	}
	if joined.String() != text {
		t.Fatal("chunk bodies do not reassemble the original text")
	}
	if got := markdownChunks(""); len(got) != 0 {
		t.Fatalf("empty text produced %d chunks", len(got))
	}
}

func TestRoomFeaturesFollowRakazo(t *testing.T) {
	limit := int64(5 << 20)
	f := roomFeatures(&rakazo.Me{MaxUploadSizeBytes: &limit, AttachmentMIMETypes: []string{"image/png", "audio/ogg"}})
	if f.Reaction != event.CapLevelRejected || f.Edit != event.CapLevelRejected || f.Delete != event.CapLevelRejected {
		t.Fatal("Rakazo cannot remove or edit; those must be rejected")
	}
	if f.File[event.MsgImage].MaxSize != limit || f.File[event.MsgImage].MimeTypes["image/png"] != event.CapLevelFullySupported {
		t.Fatalf("image features %+v", f.File[event.MsgImage])
	}
	if _, ok := f.File[event.MsgVideo]; ok {
		t.Fatal("video advertised without a video MIME type")
	}
	if _, ok := f.File[event.CapMsgVoice]; !ok {
		t.Fatal("voice not advertised for audio/ogg")
	}
	legacy := roomFeatures(nil)
	if legacy.File[event.MsgFile].MaxSize != rakazo.MaxBytes || legacy.ID == f.ID {
		t.Fatal("legacy features wrong or not distinguished")
	}
}

func TestNonceIsStablePerEventAndLogin(t *testing.T) {
	a := nonceFor("login", &event.Event{ID: id.EventID("$one")})
	if a != nonceFor("login", &event.Event{ID: id.EventID("$one")}) {
		t.Fatal("nonce not deterministic")
	}
	if a == nonceFor("login", &event.Event{ID: id.EventID("$two")}) || a == nonceFor("other", &event.Event{ID: id.EventID("$one")}) {
		t.Fatal("nonce collides")
	}
	if len(a) > 200 {
		t.Fatal("nonce exceeds Rakazo's 200-character limit")
	}
}

func TestConfigValidation(t *testing.T) {
	c := Config{}
	if err := c.validate(); err != nil || c.pollInterval.Seconds() != 5 {
		t.Fatalf("defaults: %v %v", err, c.pollInterval)
	}
	if err := (&Config{PollInterval: "10ms"}).validate(); err == nil {
		t.Fatal("too-fast poll accepted")
	}
	if err := (&Config{ResyncInterval: "soon"}).validate(); err == nil {
		t.Fatal("invalid duration accepted")
	}
}
