package tgbot

import "github.com/gotd/td/tg"

// Authorizer проверяет доступ пользователей по белому списку ALLOWED_TELEGRAM_USER_IDS.
type Authorizer struct {
	allowed map[int64]struct{}
}

// NewAuthorizer создаёт Authorizer для указанного списка разрешённых user ID.
func NewAuthorizer(userIDs []int64) *Authorizer {
	m := make(map[int64]struct{}, len(userIDs))
	for _, id := range userIDs {
		if id > 0 {
			m[id] = struct{}{}
		}
	}
	return &Authorizer{allowed: m}
}

// IsAllowed возвращает true, только если userID явно присутствует в белом списке.
func (a *Authorizer) IsAllowed(userID int64) bool {
	if a == nil || userID <= 0 {
		return false
	}
	_, ok := a.allowed[userID]
	return ok
}

// ExtractMessageUserID извлекает ID отправителя личного сообщения боту.
// Исходящие сообщения самого бота и сообщения не от пользователей отклоняются.
func (a *Authorizer) ExtractMessageUserID(msg *tg.Message) (int64, bool) {
	if msg == nil || msg.Out {
		return 0, false
	}
	peerUser, ok := msg.PeerID.(*tg.PeerUser)
	if !ok {
		return 0, false
	}
	if !a.IsAllowed(peerUser.UserID) {
		return 0, false
	}
	return peerUser.UserID, true
}
