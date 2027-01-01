package permittedview

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/viant/authz"
)

func TestPrincipalOnlyUsesConfiguredAccountProjection(t *testing.T) {
	const accountID = "17"
	tests := []struct {
		name          string
		account       map[string]any
		projectionErr error
		invalidID     bool
	}{
		{name: "preserves projected fields", account: map[string]any{"id": 17, "label": "Example account"}},
		{name: "rejects missing ID", account: map[string]any{"label": "Example account"}, invalidID: true},
		{name: "rejects wrong ID", account: map[string]any{"id": 23}, invalidID: true},
		{name: "rejects projection error", account: map[string]any{"id": 17}, projectionErr: errors.New("projection failed")},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			resolver := &AuthzResolver{
				Service: &authz.Service{Provider: &presentationPrincipalProvider{account: accountID}},
				ProjectAccount: func(_ context.Context, facts authz.Facts, id string) (map[string]any, error) {
					require.Equal(t, "user", facts.Subject)
					require.Equal(t, accountID, id)
					return tt.account, tt.projectionErr
				},
			}

			snapshot, err := resolver.Resolve(context.Background(), &Request{IncludePrincipal: true})
			switch {
			case tt.projectionErr != nil:
				require.ErrorIs(t, err, ErrUnavailable)
				require.Nil(t, snapshot)
			case tt.invalidID:
				require.Error(t, err)
				require.Nil(t, snapshot)
			default:
				require.NoError(t, err)
				require.NotNil(t, snapshot)
				require.Equal(t, tt.account, snapshot.Account)
			}
		})
	}
}
