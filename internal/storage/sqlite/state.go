package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
)

// StateRepository хранит ключ-значение состояния приложения (например, режим заливки сезона) в таблице app_state.
type StateRepository struct {
	db *sql.DB
}

// NewStateRepository создаёт репозиторий состояния поверх открытого *sql.DB.
func NewStateRepository(db *sql.DB) (*StateRepository, error) {
	if db == nil {
		return nil, fmt.Errorf("db must not be nil")
	}
	return &StateRepository{db: db}, nil
}

// Get возвращает значение по ключу из app_state. Если ключ отсутствует, возвращает "", false, nil.
func (r *StateRepository) Get(ctx context.Context, key string) (string, bool, error) {
	var val string
	err := r.db.QueryRowContext(ctx, `SELECT value FROM app_state WHERE key = ?`, key).Scan(&val)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return "", false, nil
		}
		return "", false, fmt.Errorf("get state %q: %w", key, err)
	}
	return val, true, nil
}

// Set сохраняет или обновляет значение по ключу в app_state.
func (r *StateRepository) Set(ctx context.Context, key, value string) error {
	_, err := r.db.ExecContext(ctx, `
		INSERT INTO app_state (key, value, updated_at)
		VALUES (?, ?, CURRENT_TIMESTAMP)
		ON CONFLICT(key) DO UPDATE SET
			value = excluded.value,
			updated_at = CURRENT_TIMESTAMP`,
		key, value,
	)
	if err != nil {
		return fmt.Errorf("set state %q: %w", key, err)
	}
	return nil
}

// Delete удаляет ключ из app_state.
func (r *StateRepository) Delete(ctx context.Context, key string) error {
	_, err := r.db.ExecContext(ctx, `DELETE FROM app_state WHERE key = ?`, key)
	if err != nil {
		return fmt.Errorf("delete state %q: %w", key, err)
	}
	return nil
}
