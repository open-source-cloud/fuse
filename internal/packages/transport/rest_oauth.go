package transport

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"sync"

	"golang.org/x/oauth2"
	"golang.org/x/oauth2/clientcredentials"

	"github.com/open-source-cloud/fuse/pkg/workflow"
)

// tokenCache keeps the access tokens a function got with OAuth client credentials until they expire,
// one per client. The key is a hash, so the client secret is not kept.
type tokenCache struct {
	mu     sync.Mutex
	tokens map[[sha256.Size]byte]*oauth2.Token
}

// clientCredentialsToken returns the access token for "client_id:client_secret". The token address
// may be relative to the API's base URL.
func (c *tokenCache) clientCredentialsToken(ctx context.Context, client *http.Client, auth workflow.HTTPAuth, base, credentials string) (string, error) {
	id, secret, ok := strings.Cut(credentials, ":")
	if !ok {
		return "", fmt.Errorf("input %q must be client_id:client_secret", auth.Input)
	}
	tokenURL, err := resolveURL(base, auth.TokenURL)
	if err != nil {
		return "", fmt.Errorf("token URL: %w", withoutURL(err))
	}
	key := sha256.Sum256([]byte(tokenURL + "\x00" + credentials))
	if token := c.valid(key); token != "" {
		return token, nil
	}
	config := clientcredentials.Config{ClientID: id, ClientSecret: secret, TokenURL: tokenURL, Scopes: auth.Scopes}
	token, err := config.Token(context.WithValue(ctx, oauth2.HTTPClient, client))
	if err != nil {
		return "", fmt.Errorf("get an access token from %s: %w", auth.TokenURL, tokenError(err))
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.tokens == nil {
		c.tokens = map[[sha256.Size]byte]*oauth2.Token{}
	}
	for k, t := range c.tokens {
		if !t.Valid() {
			delete(c.tokens, k)
		}
	}
	c.tokens[key] = token
	return token.AccessToken, nil
}

func (c *tokenCache) valid(key [sha256.Size]byte) string {
	c.mu.Lock()
	defer c.mu.Unlock()
	if token := c.tokens[key]; token.Valid() {
		return token.AccessToken
	}
	return ""
}

// forget drops a token the API refused, so a retry of the node gets a new one.
func (c *tokenCache) forget(accessToken string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for key, token := range c.tokens {
		if token.AccessToken == accessToken {
			delete(c.tokens, key)
		}
	}
}

// tokenError leaves out the body of the answer, which may repeat what was sent.
func tokenError(err error) error {
	var refused *oauth2.RetrieveError
	if !errors.As(err, &refused) || refused.Response == nil {
		return withoutURL(err)
	}
	if refused.ErrorCode != "" {
		return fmt.Errorf("HTTP %d: %s", refused.Response.StatusCode, refused.ErrorCode)
	}
	return fmt.Errorf("HTTP %d", refused.Response.StatusCode)
}

func resolveURL(base, reference string) (string, error) {
	b, err := url.Parse(base)
	if err != nil {
		return "", err
	}
	u, err := b.Parse(reference)
	if err != nil {
		return "", err
	}
	return u.String(), nil
}
