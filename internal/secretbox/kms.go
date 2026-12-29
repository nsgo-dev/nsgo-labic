package secretbox

import (
	"context"
	"fmt"
	"time"

	kms "cloud.google.com/go/kms/apiv1"
	"cloud.google.com/go/kms/apiv1/kmspb"
)

// kmsTimeout limits one call with its retries. A runner that claims its build waits for it.
const kmsTimeout = 10 * time.Second

// CloudKMS wraps data keys with symmetric keys of Google Cloud KMS. A key ID is the resource name of a key without a version: KMS wraps with the primary version, and finds the version of a wrapped key itself.
type CloudKMS struct {
	encrypt func(context.Context, *kmspb.EncryptRequest) (*kmspb.EncryptResponse, error)
	decrypt func(context.Context, *kmspb.DecryptRequest) (*kmspb.DecryptResponse, error)
}

// NewCloudKMS uses Google's Application Default Credentials, such as the file that GOOGLE_APPLICATION_CREDENTIALS names. It makes no call to KMS.
func NewCloudKMS(ctx context.Context) (*CloudKMS, error) {
	client, err := kms.NewKeyManagementClient(ctx)
	if err != nil {
		return nil, fmt.Errorf("cloud kms: %w", err)
	}
	return &CloudKMS{
		encrypt: func(ctx context.Context, req *kmspb.EncryptRequest) (*kmspb.EncryptResponse, error) {
			return client.Encrypt(ctx, req)
		},
		decrypt: func(ctx context.Context, req *kmspb.DecryptRequest) (*kmspb.DecryptResponse, error) {
			return client.Decrypt(ctx, req)
		},
	}, nil
}

func (k *CloudKMS) Wrap(ctx context.Context, keyID string, dataKey, additional []byte) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, kmsTimeout)
	defer cancel()
	resp, err := k.encrypt(ctx, &kmspb.EncryptRequest{Name: keyID, Plaintext: dataKey, AdditionalAuthenticatedData: additional})
	if err != nil {
		return nil, fmt.Errorf("cloud kms encrypt: %w", err)
	}
	return resp.GetCiphertext(), nil
}

func (k *CloudKMS) Unwrap(ctx context.Context, keyID string, wrapped, additional []byte) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, kmsTimeout)
	defer cancel()
	resp, err := k.decrypt(ctx, &kmspb.DecryptRequest{Name: keyID, Ciphertext: wrapped, AdditionalAuthenticatedData: additional})
	if err != nil {
		return nil, fmt.Errorf("cloud kms decrypt: %w", err)
	}
	return resp.GetPlaintext(), nil
}
