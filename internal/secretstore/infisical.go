package secretstore

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"path"
	"sync"

	infisical "github.com/infisical/go-sdk"
	sdkerrors "github.com/infisical/go-sdk/packages/errors"

	"github.com/open-source-cloud/fuse/pkg/secrets"
)

// InfisicalConfig configures the Infisical store. It signs in as a machine identity with Universal
// Auth.
type InfisicalConfig struct {
	// SiteURL is the address of a self-hosted server. Empty means Infisical Cloud.
	SiteURL      string
	ProjectID    string
	ClientID     string
	ClientSecret string
	// Path is the folder that holds the secrets in every environment.
	Path string
	// Environments maps a Fuse environment to an Infisical environment slug. One that is not
	// listed has the same name in both.
	Environments map[string]string
}

// Infisical reads secrets from an Infisical project.
type Infisical struct {
	client infisical.InfisicalClientInterface
	cfg    InfisicalConfig

	mu       sync.Mutex
	signedIn bool
}

// NewInfisical creates the store. The first sign-in happens on the first lookup, so the engine
// starts while Infisical is away. The SDK renews the token until ctx is done.
func NewInfisical(ctx context.Context, cfg InfisicalConfig) (*Infisical, error) {
	if cfg.ProjectID == "" || cfg.ClientID == "" || cfg.ClientSecret == "" {
		return nil, errors.New("infisical: set SECRETS_INFISICAL_PROJECT_ID, SECRETS_INFISICAL_CLIENT_ID and SECRETS_INFISICAL_CLIENT_SECRET")
	}
	client := infisical.NewInfisicalClient(ctx, infisical.Config{
		SiteUrl:    cfg.SiteURL,
		SilentMode: true,
		LogWriter:  io.Discard,
	})
	return &Infisical{client: client, cfg: cfg}, nil
}

// Resolve returns the secret of the environment, or ErrSecretNotFound.
func (s *Infisical) Resolve(ctx context.Context, scope secrets.Scope, name string) (secrets.SecretValue, error) {
	ctx, cancel := context.WithTimeout(ctx, requestTimeout)
	defer cancel()
	type result struct {
		value secrets.SecretValue
		err   error
	}
	// The SDK takes no context, so a lookup that passes the deadline is left to end by itself.
	done := make(chan result, 1)
	go func() {
		value, err := s.retrieve(scope, name)
		done <- result{value, err}
	}()
	select {
	case r := <-done:
		return r.value, r.err
	case <-ctx.Done():
		return secrets.SecretValue{}, fmt.Errorf("infisical: %w", ctx.Err())
	}
}

func (s *Infisical) retrieve(scope secrets.Scope, name string) (secrets.SecretValue, error) {
	at, err := locate(scope, name)
	if err != nil {
		return secrets.SecretValue{}, err
	}
	if err := s.signIn(); err != nil {
		return secrets.SecretValue{}, err
	}
	environment := scope.Environment
	if slug, ok := s.cfg.Environments[environment]; ok {
		environment = slug
	}
	secret, err := s.client.Secrets().Retrieve(infisical.RetrieveSecretOptions{
		ProjectID:              s.cfg.ProjectID,
		Environment:            environment,
		SecretPath:             path.Join("/", s.cfg.Path, at.folder),
		SecretKey:              at.key,
		ExpandSecretReferences: true,
		IncludeImports:         true,
	})
	var refused *sdkerrors.APIError
	if errors.As(err, &refused) && refused.StatusCode == http.StatusNotFound {
		return secrets.SecretValue{}, notFound(name, scope)
	}
	if err != nil {
		return secrets.SecretValue{}, fmt.Errorf("infisical: %w", err)
	}
	return secrets.NewSecretValue(secret.SecretValue), nil
}

func (s *Infisical) signIn() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.signedIn {
		return nil
	}
	if _, err := s.client.Auth().UniversalAuthLogin(s.cfg.ClientID, s.cfg.ClientSecret); err != nil {
		return fmt.Errorf("infisical: sign in: %w", err)
	}
	s.signedIn = true
	return nil
}
