package store

import (
	"bytes"
	"context"

	"github.com/jackc/pgx/v5"
)

// Kinds of a SealedValue.
const (
	SealedGitHubToken  = "github_token"
	SealedCloudAccount = "cloud_account"
)

// SealedValue is something that the secret key of the configuration encrypts, other than the signing credentials of builds. ID is that of the user or of the cloud account.
type SealedValue struct {
	Kind       string
	ID         int64
	Ciphertext []byte
}

// SealedStore changes the key of the encrypted values.
type SealedStore interface {
	SealedValues(ctx context.Context) ([]SealedValue, error)
	// ReplaceSealedValue stores the new form of a value that stays the same. It changes nothing when the value was changed since old was read.
	ReplaceSealedValue(ctx context.Context, old SealedValue, ciphertext []byte) error
}

func (p *Postgres) SealedValues(ctx context.Context) ([]SealedValue, error) {
	rows, err := p.pool.Query(ctx, `
		select 'github_token', id, github_token_ciphertext from users where length(github_token_ciphertext) > 0
		union all
		select 'cloud_account', id, credentials_ciphertext from cloud_accounts where length(credentials_ciphertext) > 0
		order by 1, 2`)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[SealedValue])
}

func (p *Postgres) ReplaceSealedValue(ctx context.Context, old SealedValue, ciphertext []byte) error {
	query := `update users set github_token_ciphertext = $3 where id = $1 and github_token_ciphertext = $2`
	if old.Kind == SealedCloudAccount {
		query = `update cloud_accounts set credentials_ciphertext = $3 where id = $1 and credentials_ciphertext = $2`
	}
	_, err := p.pool.Exec(ctx, query, old.ID, old.Ciphertext, ciphertext)
	return err
}

func (m *Memory) SealedValues(context.Context) ([]SealedValue, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := []SealedValue{}
	for kind, values := range m.sealedLocked() {
		for id, ciphertext := range values {
			if len(ciphertext) > 0 {
				out = append(out, SealedValue{Kind: kind, ID: id, Ciphertext: ciphertext})
			}
		}
	}
	return out, nil
}

func (m *Memory) ReplaceSealedValue(_ context.Context, old SealedValue, ciphertext []byte) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if values := m.sealedLocked()[old.Kind]; bytes.Equal(values[old.ID], old.Ciphertext) {
		values[old.ID] = ciphertext
	}
	return nil
}

func (m *Memory) sealedLocked() map[string]map[int64][]byte {
	return map[string]map[int64][]byte{SealedGitHubToken: m.tokens, SealedCloudAccount: m.cloudSecrets}
}
