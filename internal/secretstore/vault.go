package secretstore

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path"
	"strings"
	"sync"

	vault "github.com/hashicorp/vault/api"

	"github.com/open-source-cloud/fuse/pkg/secrets"
)

// vaultValueKey is the key that holds the value of a plain secret, as in
// `vault kv put secret/fuse/production/API_KEY value=...`.
const vaultValueKey = "value"

// kubernetesTokenPath is where Kubernetes mounts the pod's service account token.
const kubernetesTokenPath = "/var/run/secrets/kubernetes.io/serviceaccount/token" //nolint:gosec // a path, not a credential

// VaultConfig configures the HashiCorp Vault store. The address, namespace, TLS settings and a fixed
// token come from the standard VAULT_* variables, which the client library reads.
type VaultConfig struct {
	// Mount is the path of the KV version 2 engine.
	Mount string
	// Prefix is the folder that holds one folder per environment.
	Prefix string
	// RoleID and SecretID sign in with AppRole.
	RoleID   string
	SecretID string
	// KubernetesRole signs in with the pod's service account.
	KubernetesRole string
}

// Vault reads secrets from a KV version 2 engine of HashiCorp Vault or OpenBao.
type Vault struct {
	client *vault.Client
	cfg    VaultConfig
	login  func(ctx context.Context) (string, error) // nil with a fixed token

	mu sync.Mutex
}

// NewVault creates the store. The first sign-in happens on the first lookup, so the engine starts
// while Vault is away.
func NewVault(cfg VaultConfig) (*Vault, error) {
	conf := vault.DefaultConfig()
	if conf.Error != nil {
		return nil, fmt.Errorf("vault: %w", conf.Error)
	}
	client, err := vault.NewClient(conf)
	if err != nil {
		return nil, fmt.Errorf("vault: %w", err)
	}
	v := &Vault{client: client, cfg: cfg}
	switch {
	case cfg.RoleID != "":
		v.login = v.appRoleLogin
	case cfg.KubernetesRole != "":
		v.login = v.kubernetesLogin
	case client.Token() == "":
		return nil, errors.New("vault: set VAULT_TOKEN, SECRETS_VAULT_ROLE_ID or SECRETS_VAULT_KUBERNETES_ROLE")
	}
	if v.login != nil {
		client.ClearToken()
	}
	return v, nil
}

// Resolve returns the secret of the environment, or ErrSecretNotFound.
func (v *Vault) Resolve(ctx context.Context, scope secrets.Scope, name string) (secrets.SecretValue, error) {
	ctx, cancel := context.WithTimeout(ctx, requestTimeout)
	defer cancel()
	at, err := locate(scope, name)
	if err != nil {
		return secrets.SecretValue{}, err
	}
	secretPath, key := path.Join(v.cfg.Prefix, scope.Environment, at.key), vaultValueKey
	if at.folder != "" {
		secretPath, key = path.Join(v.cfg.Prefix, scope.Environment, at.folder), at.key
	}

	data, err := v.read(ctx, secretPath)
	if errors.Is(err, vault.ErrSecretNotFound) {
		return secrets.SecretValue{}, notFound(name, scope)
	}
	if err != nil {
		return secrets.SecretValue{}, fmt.Errorf("vault: %w", err)
	}
	value, ok := data[key]
	if !ok || value == nil {
		return secrets.SecretValue{}, notFound(name, scope)
	}
	return secrets.NewSecretValue(fmt.Sprint(value)), nil
}

// read signs in when there is no token yet, and once more when the token is refused, because a
// token that expired answers the same as one without permission.
func (v *Vault) read(ctx context.Context, secretPath string) (map[string]any, error) {
	token := v.client.Token()
	if token == "" {
		if err := v.signIn(ctx, token); err != nil {
			return nil, err
		}
		token = v.client.Token()
	}
	secret, err := v.client.KVv2(v.cfg.Mount).Get(ctx, secretPath)
	var refused *vault.ResponseError
	if v.login != nil && errors.As(err, &refused) && refused.StatusCode == http.StatusForbidden {
		if err := v.signIn(ctx, token); err != nil {
			return nil, err
		}
		secret, err = v.client.KVv2(v.cfg.Mount).Get(ctx, secretPath)
	}
	if err != nil {
		return nil, err
	}
	return secret.Data, nil
}

// signIn replaces the token old, unless another lookup already did.
func (v *Vault) signIn(ctx context.Context, old string) error {
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.client.Token() != old {
		return nil
	}
	token, err := v.login(ctx)
	if err != nil {
		return fmt.Errorf("sign in: %w", err)
	}
	v.client.SetToken(token)
	return nil
}

func (v *Vault) appRoleLogin(ctx context.Context) (string, error) {
	return v.loginAt(ctx, "auth/approle/login", map[string]any{"role_id": v.cfg.RoleID, "secret_id": v.cfg.SecretID})
}

func (v *Vault) kubernetesLogin(ctx context.Context) (string, error) {
	jwt, err := os.ReadFile(kubernetesTokenPath)
	if err != nil {
		return "", err
	}
	return v.loginAt(ctx, "auth/kubernetes/login", map[string]any{
		"role": v.cfg.KubernetesRole, "jwt": strings.TrimSpace(string(jwt)),
	})
}

func (v *Vault) loginAt(ctx context.Context, loginPath string, data map[string]any) (string, error) {
	// A copy without the old token, which Vault would refuse along with the sign-in.
	client, err := v.client.CloneWithHeaders()
	if err != nil {
		return "", err
	}
	client.ClearToken()
	secret, err := client.Logical().WriteWithContext(ctx, loginPath, data)
	if err != nil {
		return "", err
	}
	if secret == nil || secret.Auth == nil {
		return "", errors.New("vault returned no token")
	}
	return secret.Auth.ClientToken, nil
}

func notFound(name string, scope secrets.Scope) error {
	return fmt.Errorf("%w: %q (environment %q)", secrets.ErrSecretNotFound, name, scope.Environment)
}
