package services

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/open-source-cloud/fuse/pkg/secrets"
)

// defaultDSNField is the credential field that holds a connection string.
const defaultDSNField = "dsn"

// ErrDataModelConnection is returned when a request does not name one stored connection string.
var ErrDataModelConnection = errors.New("give either credential or secret, the stored connection string of the database")

// storedConnection names a stored connection string: a credential ("erp", or "erp.url" for a field
// other than dsn) or a secret.
type storedConnection struct {
	credential  string
	secret      string
	environment string
}

func (c storedConnection) check() error {
	if (c.credential == "") == (c.secret == "") {
		return ErrDataModelConnection
	}
	return nil
}

func storedDSN(ctx context.Context, store secrets.SecretStore, c storedConnection) (string, error) {
	if err := c.check(); err != nil {
		return "", err
	}
	resolve := func(name string) (string, error) {
		value, err := store.Resolve(ctx, secrets.Scope{Environment: c.environment}, name)
		if err != nil {
			return "", err
		}
		return value.Reveal(), nil
	}
	name, shown := c.secret, "secret "+c.secret
	if c.credential != "" {
		// Field names have no dot and credential ids may, so the field is after the last one. The
		// whole name is tried first, since erp.prod may be an id.
		shown = "credential " + c.credential
		name = secrets.CredentialSecretName(c.credential, defaultDSNField)
		if value, err := resolve(name); err == nil {
			return value, nil
		}
		dot := strings.LastIndex(c.credential, ".")
		if dot < 0 {
			return "", fmt.Errorf("%w: %s has no %s field in this environment", ErrDataModelConnection, shown, defaultDSNField)
		}
		name = secrets.CredentialSecretName(c.credential[:dot], c.credential[dot+1:])
	}
	value, err := resolve(name)
	if err != nil {
		return "", fmt.Errorf("%w: %s not found in this environment", ErrDataModelConnection, shown)
	}
	return value, nil
}
