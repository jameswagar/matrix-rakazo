package connector

import "testing"

// The cursor is the at-least-once guarantee: it must never move past a
// message whose handling failed, even if later messages succeeded.
func TestCursorNeverPassesAFailure(t *testing.T) {
	st := &chatState{cursor: 10, queued: 13, loaded: true}
	if !st.record(11, true) {
		t.Fatal("success did not move the cursor")
	}
	if st.record(12, false) {
		t.Fatal("failure moved the cursor")
	}
	if st.record(13, true) {
		t.Fatal("cursor moved past a failure")
	}
	if st.cursor != 11 || st.failedAt != 12 {
		t.Fatalf("cursor %d failedAt %d", st.cursor, st.failedAt)
	}
	// An older success never moves the cursor backwards.
	if st.record(9, true) || st.cursor != 11 {
		t.Fatalf("cursor moved backwards to %d", st.cursor)
	}
	// A lower failure replaces a higher one.
	st.record(11, false)
	if st.failedAt != 11 {
		t.Fatalf("failedAt %d", st.failedAt)
	}
}
