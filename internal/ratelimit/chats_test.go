package ratelimit

import (
	"fmt"
	"testing"
	"time"
)

func chatTestConfig() Config {
	return Config{
		MinSendInterval:   time.Second,
		MaxSendsPerHour:   10,
		MaxChatsPerHour:   3,
		MaxUsyncPerMinute: 2,
	}
}

func TestAllowSendTo_DistinctChatCap(t *testing.T) {
	l, advance := newTestLimiter(t, chatTestConfig())
	for i := 0; i < 3; i++ {
		if d := l.AllowSendTo(fmt.Sprintf("chat-%d", i), true); !d.Allowed {
			t.Fatalf("chat %d should pass: %+v", i, d)
		}
		advance(time.Minute)
	}
	d := l.AllowSendTo("chat-new", true)
	if d.Allowed {
		t.Fatal("a fourth distinct chat in the hour must be refused")
	}
	if d.Reason != "hourly distinct-chat cap reached" {
		t.Errorf("Reason = %q", d.Reason)
	}
	// chat-0 was used at minute 0; now is minute 3, so it frees at minute 60.
	if d.RetryAfter != 57*time.Minute {
		t.Errorf("RetryAfter = %s, want 57m", d.RetryAfter)
	}
	// A chat already in the window is still allowed.
	if d := l.AllowSendTo("chat-1", true); !d.Allowed {
		t.Fatalf("repeat send to a known chat should pass: %+v", d)
	}
	// After the oldest chat leaves the window, a new chat fits again.
	advance(57 * time.Minute)
	if d := l.AllowSendTo("chat-new", true); !d.Allowed {
		t.Fatalf("new chat after the window should pass: %+v", d)
	}
}

func TestAllowSendTo_RepeatChatRefreshesWindow(t *testing.T) {
	l, advance := newTestLimiter(t, chatTestConfig())
	for _, c := range []string{"a", "b", "c"} {
		if !l.AllowSendTo(c, true).Allowed {
			t.Fatalf("%s should pass", c)
		}
		advance(time.Minute)
	}
	advance(50 * time.Minute)
	if !l.AllowSendTo("a", true).Allowed { // "a" moves to the tail
		t.Fatal("repeat a should pass")
	}
	advance(8 * time.Minute) // b (minute 1) has now left the window; a has not
	if !l.AllowSendTo("d", true).Allowed {
		t.Fatal("d should pass once b expired")
	}
	if l.AllowSendTo("e", true).Allowed {
		t.Fatal("e must be refused: a, c and d are in the window")
	}
}

func TestAllowSendTo_DeniedSendDoesNotConsumeChat(t *testing.T) {
	cfg := chatTestConfig()
	cfg.MinSendInterval = time.Hour
	l, _ := newTestLimiter(t, cfg)
	if !l.AllowSendTo("a", true).Allowed {
		t.Fatal("first send should pass")
	}
	for _, c := range []string{"b", "c", "d"} {
		if l.AllowSendTo(c, true).Allowed {
			t.Fatalf("%s must be refused by the interval floor", c)
		}
	}
	if got := len(l.chatSends); got != 1 {
		t.Fatalf("refused sends recorded chats: %d, want 1", got)
	}
}

func TestAllowSendTo_HourlySendCapStillApplies(t *testing.T) {
	cfg := chatTestConfig()
	cfg.MaxSendsPerHour = 2
	l, advance := newTestLimiter(t, cfg)
	for i := 0; i < 2; i++ {
		if !l.AllowSendTo("same", true).Allowed {
			t.Fatalf("send %d should pass", i)
		}
		advance(time.Minute)
	}
	if d := l.AllowSendTo("same", true); d.Allowed || d.Reason != "hourly send cap reached" {
		t.Fatalf("third send = %+v, want the hourly send cap", d)
	}
}

func TestAllowSendTo_ZeroChatCapIsUpstream(t *testing.T) {
	cfg := chatTestConfig()
	cfg.MaxChatsPerHour = 0
	l, advance := newTestLimiter(t, cfg)
	for i := 0; i < 10; i++ {
		if d := l.AllowSendTo(fmt.Sprintf("c%d", i), true); !d.Allowed {
			t.Fatalf("send %d: %+v", i, d)
		}
		advance(time.Minute)
	}
}

func TestConfigWithOverrides(t *testing.T) {
	base := DefaultConfig()
	if got := base.WithOverrides(0, 0); got != base {
		t.Fatalf("zero overrides changed the config: %+v", got)
	}
	got := base.WithOverrides(12, 5)
	if got.MaxSendsPerHour != 12 || got.MaxChatsPerHour != 5 || got.MinSendInterval != base.MinSendInterval {
		t.Fatalf("overrides = %+v", got)
	}
}
