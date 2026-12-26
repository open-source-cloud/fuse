package secretstore

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path"
	"regexp"
	"strings"

	"github.com/open-source-cloud/fuse/pkg/secrets"
)

// errNoEntry is returned by a cloud client for an entry that does not exist.
var errNoEntry = errors.New("no such entry")

// cloudStore reads secrets from the secret manager of a cloud. The clouds differ in how an entry is
// named and read.
type cloudStore struct {
	cloud  string
	prefix string
	// entryName builds the name of an entry from the environment and the secret's own name.
	entryName func(prefix, environment, name string) (string, error)
	// read returns the current value of an entry, or errNoEntry.
	read func(ctx context.Context, entry string) (string, error)
	// fieldEntries is true when each field of a credential is an entry. Otherwise the credential is
	// one entry that holds a JSON object, so it costs and rotates as one secret.
	fieldEntries bool
}

// Resolve returns the secret of the environment, or ErrSecretNotFound.
func (s *cloudStore) Resolve(ctx context.Context, scope secrets.Scope, name string) (secrets.SecretValue, error) {
	ctx, cancel := context.WithTimeout(ctx, requestTimeout)
	defer cancel()
	at, err := locate(scope, name)
	if err != nil {
		return secrets.SecretValue{}, err
	}
	isObject := at.folder != "" && !s.fieldEntries
	own := name
	if isObject {
		own = at.folder
	}
	entry, err := s.entryName(s.prefix, scope.Environment, own)
	if err != nil {
		return secrets.SecretValue{}, fmt.Errorf("%s: %w", s.cloud, err)
	}
	value, err := s.read(ctx, entry)
	if errors.Is(err, errNoEntry) {
		return secrets.SecretValue{}, notFound(name, scope)
	}
	if err != nil {
		return secrets.SecretValue{}, fmt.Errorf("%s: %w", s.cloud, err)
	}
	if !isObject {
		return secrets.NewSecretValue(value), nil
	}
	field, ok, err := objectField(value, at.key)
	if err != nil {
		return secrets.SecretValue{}, fmt.Errorf("%s: secret %s must hold a JSON object with the fields of the credential", s.cloud, entry)
	}
	if !ok {
		return secrets.SecretValue{}, notFound(name, scope)
	}
	return secrets.NewSecretValue(field), nil
}

// objectField returns one key of a JSON object. A value that is not a string, such as a port, is
// returned as it is written.
func objectField(object, key string) (value string, ok bool, err error) {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal([]byte(object), &fields); err != nil {
		return "", false, err
	}
	raw, ok := fields[key]
	if !ok || string(raw) == "null" {
		return "", false, nil
	}
	if json.Unmarshal(raw, &value) == nil {
		return value, true, nil
	}
	return string(raw), true, nil
}

// pathName names an entry as a path, as in fuse/production/API_KEY.
func pathName(prefix, environment, name string) (string, error) {
	return path.Join(prefix, environment, name), nil
}

// flatSeparator joins the parts of a name in the clouds that allow no slash.
const flatSeparator = "--"

// flatName names an entry as in fuse--production--API_KEY, after replacing the characters that the
// cloud does not allow. The environment must match allowed, which excludes the separator and any
// character that is replaced: otherwise two environments could read each other's secrets.
func flatName(allowed *regexp.Regexp, replacer *strings.Replacer) func(prefix, environment, name string) (string, error) {
	return func(prefix, environment, name string) (string, error) {
		if !allowed.MatchString(environment) {
			return "", fmt.Errorf("environment %q cannot be part of a secret name here (it must match %s)", environment, allowed)
		}
		name = replacer.Replace(strings.ReplaceAll(name, "/", flatSeparator))
		if prefix == "" {
			return environment + flatSeparator + name, nil
		}
		return prefix + flatSeparator + environment + flatSeparator + name, nil
	}
}

// withFallback asks next for the names that first does not have.
type withFallback struct{ first, next secrets.SecretStore }

// WithFallback returns a store that looks in next for the secrets that are not in store. An error
// of store is returned, not hidden behind the value of next.
func WithFallback(store, next secrets.SecretStore) secrets.SecretStore {
	return withFallback{first: store, next: next}
}

// Resolve returns the value of the first store that has it.
func (s withFallback) Resolve(ctx context.Context, scope secrets.Scope, name string) (secrets.SecretValue, error) {
	value, err := s.first.Resolve(ctx, scope, name)
	if errors.Is(err, secrets.ErrSecretNotFound) {
		return s.next.Resolve(ctx, scope, name)
	}
	return value, err
}

type managedWithFallback struct {
	secrets.ManagedSecretStore
	next secrets.SecretStore
}

// WithManagedFallback is WithFallback for a store that Fuse writes to. Set, List and Delete only reach
// store, so a deleted name that next also has is read from next again.
func WithManagedFallback(store secrets.ManagedSecretStore, next secrets.SecretStore) secrets.ManagedSecretStore {
	return managedWithFallback{ManagedSecretStore: store, next: next}
}

// Resolve returns the value of the first store that has it.
func (s managedWithFallback) Resolve(ctx context.Context, scope secrets.Scope, name string) (secrets.SecretValue, error) {
	return WithFallback(s.ManagedSecretStore, s.next).Resolve(ctx, scope, name)
}
