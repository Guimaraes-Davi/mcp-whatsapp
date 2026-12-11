package ratelimit

import (
	"time"
)

// Fork addition (Guimaraes-Davi/mcp-whatsapp): a cap on distinct chats per
// trailing hour, on top of the upstream send caps. Sending ten messages to
// one chat is a conversation; sending one message to fifteen chats in an
// hour is the shape of a broadcast, which is what gets accounts restricted.

// chatSend records the latest admitted send to one chat.
type chatSend struct {
	chat string
	at   time.Time
}

// AllowSendTo is AllowSend plus the distinct-chat cap: chat is a stable key
// for the destination (its non-device JID). A send to a chat already used in
// the trailing hour never counts against the cap. A denied decision does not
// consume budget.
func (l *Limiter) AllowSendTo(chat string, isContact bool) Decision {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.clock()

	l.chatSends = pruneChatsAtOrBefore(l.chatSends, now.Add(-time.Hour))
	known := false
	for _, c := range l.chatSends {
		if c.chat == chat {
			known = true
			break
		}
	}
	if !known && l.cfg.MaxChatsPerHour > 0 && len(l.chatSends) >= l.cfg.MaxChatsPerHour {
		// chatSends is ordered by last use, so its head frees up first.
		wait := l.chatSends[0].at.Add(time.Hour).Sub(now)
		if wait < 0 {
			wait = 0
		}
		return Decision{Allowed: false, RetryAfter: wait, Reason: "hourly distinct-chat cap reached"}
	}

	d := l.allowSendLocked(isContact)
	if d.Allowed {
		l.chatSends = touchChat(l.chatSends, chat, now)
	}
	return d
}

// WithOverrides returns cfg with the fork's environment overrides applied.
// Zero values leave the corresponding field unchanged.
func (cfg Config) WithOverrides(maxSendsPerHour, maxChatsPerHour int) Config {
	if maxSendsPerHour > 0 {
		cfg.MaxSendsPerHour = maxSendsPerHour
	}
	if maxChatsPerHour > 0 {
		cfg.MaxChatsPerHour = maxChatsPerHour
	}
	return cfg
}

// touchChat moves chat to the tail with timestamp now, keeping the slice
// ordered by last use.
func touchChat(s []chatSend, chat string, now time.Time) []chatSend {
	out := s[:0]
	for _, c := range s {
		if c.chat != chat {
			out = append(out, c)
		}
	}
	return append(out, chatSend{chat: chat, at: now})
}

// pruneChatsAtOrBefore drops chats last used at or before cutoff, so a chat
// frees up exactly when the RetryAfter reported for it has elapsed.
func pruneChatsAtOrBefore(s []chatSend, cutoff time.Time) []chatSend {
	out := s[:0]
	for _, c := range s {
		if c.at.After(cutoff) {
			out = append(out, c)
		}
	}
	return out
}
