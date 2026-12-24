package http

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"strings"

	"github.com/open-source-cloud/fuse/pkg/workflow"
)

const (
	defaultLoginUserField     = "username"
	defaultLoginPasswordField = "password"
	// maxLoginPage is how much of the answer to a login is read, so the connection can be reused.
	maxLoginPage = 1 << 20
)

var (
	// ErrLoginInput is returned when a login has no user or password, or an invalid address
	ErrLoginInput = errors.New("login: loginUrl must be an absolute http or https URL, with loginUser and loginPassword")
	// ErrLoginRefused is returned when the site gives no session for the user and password
	ErrLoginRefused = errors.New("login: the site gave no session cookie for the download address")
	// ErrLoginRedirect is returned when a login form is redirected to another site
	ErrLoginRedirect = errors.New("login: redirected to another site")
)

// signIn sends the login form when loginUrl is set, and returns the cookies of the session. They
// live only in this node: they are not part of its output, which is journaled.
func signIn(ctx context.Context, input *workflow.FunctionInput, target *url.URL, userAgent string) (http.CookieJar, error) {
	if input.GetStr("loginUrl") == "" {
		return nil, nil
	}
	user, password := input.GetStr("loginUser"), input.GetStr("loginPassword")
	address, err := absoluteURL(input.GetStr("loginUrl"))
	if err != nil || user == "" || password == "" {
		return nil, ErrLoginInput
	}
	form := url.Values{}
	form.Set(orDefault(input.GetStr("loginUserField"), defaultLoginUserField), user)
	form.Set(orDefault(input.GetStr("loginPasswordField"), defaultLoginPasswordField), password)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, address.String(), strings.NewReader(form.Encode()))
	if err != nil {
		return nil, ErrLoginInput
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	if userAgent != "" {
		req.Header.Set("User-Agent", userAgent)
	}

	jar, err := cookiejar.New(nil)
	if err != nil {
		return nil, fmt.Errorf("login: %w", err)
	}
	client := &http.Client{Jar: jar, CheckRedirect: stayOnSite}
	resp, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("login: %w", withoutURL(err))
	}
	defer func() { _ = resp.Body.Close() }()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, maxLoginPage))
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return nil, fmt.Errorf("login: the server answered %s", resp.Status)
	}
	if len(jar.Cookies(target)) == 0 {
		return nil, ErrLoginRefused
	}
	return jar, nil
}

// stayOnSite refuses a redirect to another host or scheme: a 307 or 308 would send the password there.
func stayOnSite(req *http.Request, via []*http.Request) error {
	if len(via) >= maxDownloadRedirects {
		return ErrTooManyRedirects
	}
	if req.URL.Host != via[0].URL.Host || req.URL.Scheme != via[0].URL.Scheme {
		return ErrLoginRedirect
	}
	return nil
}

func orDefault(value, def string) string {
	if value == "" {
		return def
	}
	return value
}
