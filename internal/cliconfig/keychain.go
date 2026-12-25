package cliconfig

import (
	"errors"

	"github.com/zalando/go-keyring"
)

// Keychain keeps API keys.
type Keychain interface {
	Set(account, key string) error
	Get(account string) (string, error)
	// Delete removes a key. A key that is not there is not an error.
	Delete(account string) error
}

// keychainService groups the keys of this program in the keychain.
const keychainService = "fuse-cli"

// SystemKeychain is the macOS keychain, the Windows credential manager or, on Linux, the secret
// service of the desktop. A server without a desktop has none, and every call fails there.
type SystemKeychain struct{}

// Set implements Keychain.
func (SystemKeychain) Set(account, key string) error {
	return keyring.Set(keychainService, account, key)
}

// Get implements Keychain.
func (SystemKeychain) Get(account string) (string, error) {
	return keyring.Get(keychainService, account)
}

// Delete implements Keychain.
func (SystemKeychain) Delete(account string) error {
	err := keyring.Delete(keychainService, account)
	if errors.Is(err, keyring.ErrNotFound) {
		return nil
	}
	return err
}
