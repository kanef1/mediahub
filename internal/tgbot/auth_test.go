package tgbot

import (
	"testing"

	"github.com/gotd/td/tg"
)

func TestAuthorizer(t *testing.T) {
	auth := NewAuthorizer([]int64{1001, 2002})

	if !auth.IsAllowed(1001) || !auth.IsAllowed(2002) {
		t.Fatal("expected allowed user IDs to pass")
	}
	if auth.IsAllowed(9999) || auth.IsAllowed(0) || auth.IsAllowed(-5) {
		t.Fatal("expected unauthorized or invalid user IDs to be rejected")
	}

	// Пустой список запрещает доступ всем (fail-closed).
	emptyAuth := NewAuthorizer(nil)
	if emptyAuth.IsAllowed(1001) {
		t.Fatal("expected empty whitelist to reject all users")
	}

	// Разрешённый пользователь в личном диалоге.
	id, ok := auth.ExtractMessageUserID(&tg.Message{
		PeerID: &tg.PeerUser{UserID: 1001},
	})
	if !ok || id != 1001 {
		t.Fatalf("expected user 1001, got id=%d ok=%v", id, ok)
	}

	// Исходящее сообщение от самого бота должно игнорироваться.
	if _, ok := auth.ExtractMessageUserID(&tg.Message{
		Out:    true,
		PeerID: &tg.PeerUser{UserID: 1001},
	}); ok {
		t.Fatal("expected outgoing message to be ignored")
	}

	// Неизвестный пользователь должен игнорироваться.
	if _, ok := auth.ExtractMessageUserID(&tg.Message{
		PeerID: &tg.PeerUser{UserID: 777},
	}); ok {
		t.Fatal("expected unknown user message to be ignored")
	}
}
