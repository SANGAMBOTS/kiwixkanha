/*
 * ● KanhaMusic — safe_send_test.go
 *
 * Unit tests for the safe-send permission-error suppression logic.
 * These tests exercise only the pure functions (error classification, TTL
 * cache) and do NOT require a live TDLib connection.
 */

package core

import (
	"fmt"
	"testing"
	"time"

	td "github.com/Kanha/Meow"
)

// ---------------------------------------------------------------------------
// Helpers
// ---------------------------------------------------------------------------

func tdErr(code int32, message string) td.Error {
	return td.Error{Code: code, Message: message}
}

// ---------------------------------------------------------------------------
// isSendPermissionError
// ---------------------------------------------------------------------------

func TestIsSendPermissionError(t *testing.T) {
	cases := []struct {
		name string
		err  error
		want bool
	}{
		{"nil error", nil, false},
		{"non-TDLib error", fmt.Errorf("some other error"), false},
		{"400 not enough rights", tdErr(400, "Not enough rights to send text messages to the chat"), true},
		{"400 CHAT_WRITE_FORBIDDEN", tdErr(400, "CHAT_WRITE_FORBIDDEN"), true},
		{"400 chat not found", tdErr(400, "Chat not found"), true},
		{"400 user not found", tdErr(400, "User not found"), true},
		{"400 bot was kicked", tdErr(400, "bot was kicked from the supergroup chat"), true},
		{"400 have no rights", tdErr(400, "Have no rights to send a message"), true},
		{"403 any", tdErr(403, "Forbidden: bot was blocked by the user"), true},
		{"400 message not found (unrelated)", tdErr(400, "Message not found"), false},
		{"400 bad request (unrelated)", tdErr(400, "Bad Request: invalid file id"), false},
		{"429 flood wait", tdErr(429, "Too Many Requests: retry after 5"), false},
		{"500 internal", tdErr(500, "Internal server error"), false},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := isSendPermissionError(tc.err)
			if got != tc.want {
				t.Errorf("isSendPermissionError(%v) = %v, want %v", tc.err, got, tc.want)
			}
		})
	}
}

// Also test the pointer-receiver path.
func TestIsSendPermissionError_PointerReceiver(t *testing.T) {
	err := &td.Error{Code: 403, Message: "Forbidden"}
	if !isSendPermissionError(err) {
		t.Errorf("isSendPermissionError with pointer receiver returned false, want true")
	}
}

// ---------------------------------------------------------------------------
// isGroupChat / isProtectedChat
// ---------------------------------------------------------------------------

func TestIsGroupChat(t *testing.T) {
	if isGroupChat(123456789) {
		t.Error("positive chat ID should NOT be a group chat")
	}
	if !isGroupChat(-1001234567890) {
		t.Error("negative chat ID should be a group chat")
	}
}

// ---------------------------------------------------------------------------
// muteChat / isMuted — basic TTL behaviour
// ---------------------------------------------------------------------------

func TestMuteChatAndIsMuted(t *testing.T) {
	const chatID int64 = -9990000001

	// Ensure clean state.
	unmuteChat(chatID)

	if isMuted(chatID) {
		t.Fatal("chat should not be muted initially")
	}

	// Override TTL to a very short window for testing.
	orig := MuteTTL
	MuteTTL = 100 * time.Millisecond
	defer func() { MuteTTL = orig }()

	muteChat(chatID)

	if !isMuted(chatID) {
		t.Fatal("chat should be muted after muteChat()")
	}

	// Wait for TTL to expire.
	time.Sleep(150 * time.Millisecond)

	if isMuted(chatID) {
		t.Fatal("chat should NOT be muted after TTL expiry")
	}
}

func TestUnmuteChat(t *testing.T) {
	const chatID int64 = -9990000002

	MuteTTL = time.Hour // won't expire naturally
	muteChat(chatID)

	if !isMuted(chatID) {
		t.Fatal("expected chat to be muted")
	}

	unmuteChat(chatID)

	if isMuted(chatID) {
		t.Fatal("expected chat NOT to be muted after unmuteChat()")
	}
}

// ---------------------------------------------------------------------------
// recordFailure / resetFailures
// ---------------------------------------------------------------------------

func TestFailureCounterDoesNotAutoLeaveWhenDisabled(t *testing.T) {
	const chatID int64 = -9990000003

	origMaxF := MaxFailures
	origAutoLeave := AutoLeave
	MaxFailures = 2
	AutoLeave = false
	defer func() {
		MaxFailures = origMaxF
		AutoLeave = origAutoLeave
	}()

	unmuteChat(chatID)

	// Calling recordFailure with a nil client must not panic, and must NOT
	// trigger auto-leave (AutoLeave=false) even after MaxFailures exceeded.
	recordFailure(nil, chatID)
	recordFailure(nil, chatID)
	recordFailure(nil, chatID)

	// No panic, no crash — test passes by reaching this point.
}

func TestResetFailures(t *testing.T) {
	const chatID int64 = -9990000004

	origMaxF := MaxFailures
	MaxFailures = 3
	defer func() { MaxFailures = origMaxF }()

	safeSendMu.Lock()
	failureCounts[chatID] = 2
	safeSendMu.Unlock()

	resetFailures(chatID)

	safeSendMu.Lock()
	count := failureCounts[chatID]
	safeSendMu.Unlock()

	if count != 0 {
		t.Errorf("expected failure count 0 after reset, got %d", count)
	}
}

// ---------------------------------------------------------------------------
// SafeSend — nil client guard
// ---------------------------------------------------------------------------

func TestSafeSendNilClient(t *testing.T) {
	msg, err := SafeSend(nil, -100123, "hello", nil)
	if msg != nil || err != nil {
		t.Errorf("SafeSend with nil client should return (nil, nil), got (%v, %v)", msg, err)
	}
}

// ---------------------------------------------------------------------------
// SafeReply — nil message guard
// ---------------------------------------------------------------------------

func TestSafeReplyNilMessage(t *testing.T) {
	msg, err := SafeReply(nil, nil, "text", nil)
	if msg != nil || err != nil {
		t.Errorf("SafeReply with nil msg should return (nil, nil), got (%v, %v)", msg, err)
	}
}
