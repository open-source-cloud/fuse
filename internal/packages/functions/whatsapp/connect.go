package whatsapp

import (
	"context"
	"errors"
	"net/url"
	"time"

	"github.com/open-source-cloud/fuse/pkg/workflow"
)

// CredentialType is the type of the credential saved by connect
const CredentialType = "whatsapp"

// ErrNoCredentialStore is returned when connect runs without a credential store
var ErrNoCredentialStore = errors.New("whatsapp connect: no credential store is configured")

func connectMetadata() workflow.FunctionMetadata {
	return metadataWith([]workflow.ParameterSchema{
		p("code", "string", true, "Code returned by Embedded Signup (FB.login with your configuration id)"),
		p("appId", "string", true, "Meta app id"),
		p("appSecret", "string", true, "Meta app secret. Map it from a credential"),
		{Name: "credentialId", Type: "string", Description: "Credential to save the connection in", Default: "whatsapp"},
		p("wabaId", "string", false, "WhatsApp Business account id from the Embedded Signup session event. Found from the token when empty"),
		p("phoneNumberId", "string", false, "Phone number id from the session event. The first number of the account when empty"),
		p("redirectUri", "string", false, "Redirect URI, only if the login used one"),
		p("pin", "string", false, "Six digit PIN to register the number on the Cloud API (new numbers only)"),
		p("apiVersion", "string", false, "Graph API version"),
		{Name: "timeout", Type: "int", Description: "Timeout in seconds", Default: 60},
	}, []workflow.ParameterSchema{
		p("credentialId", "string", false, "Credential holding token, wabaId, phoneNumberId and appSecret"),
		p("wabaId", "string", false, "WhatsApp Business account id"),
		p("phoneNumberId", "string", false, "Business phone number id"),
		p("displayPhoneNumber", "string", false, "The phone number"),
	})
}

type connection struct {
	version, appID, appSecret string
	token, wabaID, phoneID    string
	display                   string
}

// connect finishes Meta's Embedded Signup: it exchanges the code for a business token, finds the
// account and number, subscribes the app to the account's webhooks, optionally registers the
// number, and saves everything as a credential (ADR-0031). The token never appears in the output.
func (w *whatsapp) connect(execInfo *workflow.ExecutionInfo) (workflow.FunctionResult, error) {
	input := execInfo.Input
	if w.creds == nil {
		return workflow.NewFunctionResultError(ErrNoCredentialStore)
	}
	if err := required(input, "code", "appId", "appSecret"); err != nil {
		return workflow.NewFunctionResultError(err)
	}
	c := &connection{
		version: input.GetStr("apiVersion"), appID: input.GetStr("appId"), appSecret: input.GetStr("appSecret"),
		wabaID: input.GetStr("wabaId"), phoneID: input.GetStr("phoneNumberId"),
	}
	if err := checkVersion(c.version); err != nil {
		return workflow.NewFunctionResultError(err)
	}
	for name, id := range map[string]string{"wabaId": c.wabaID, "phoneNumberId": c.phoneID} {
		if id == "" {
			continue
		}
		if err := checkID(name, id); err != nil {
			return workflow.NewFunctionResultError(err)
		}
	}
	ctx, cancel := timeoutContext(input, time.Minute)
	defer cancel()

	steps := []func(context.Context) error{
		func(ctx context.Context) error {
			return w.exchangeCode(ctx, c, input.GetStr("code"), input.GetStr("redirectUri"))
		},
		func(ctx context.Context) error { return w.findAccount(ctx, c) },
		func(ctx context.Context) error { return w.findNumber(ctx, c) },
		func(ctx context.Context) error {
			return w.api.postJSON(ctx, c.token, w.api.endpoint(c.version, c.wabaID, "subscribed_apps"), map[string]any{}, nil)
		},
	}
	if pin := input.GetStr("pin"); pin != "" {
		steps = append(steps, func(ctx context.Context) error {
			return w.api.postJSON(ctx, c.token, w.api.endpoint(c.version, c.phoneID, "register"),
				map[string]any{"messaging_product": "whatsapp", "pin": pin}, nil)
		})
	}
	for _, step := range steps {
		if err := step(ctx); err != nil {
			return errorResult(err)
		}
	}

	credentialID := input.GetStr("credentialId")
	if credentialID == "" {
		credentialID = "whatsapp"
	}
	fields := map[string]string{"token": c.token, "wabaId": c.wabaID, "phoneNumberId": c.phoneID, "appSecret": c.appSecret}
	cred := workflow.NewCredential(credentialID, CredentialType, "WhatsApp "+c.display, []string{"token", "wabaId", "phoneNumberId", "appSecret"})
	if _, err := w.creds.Save(cred, fields, execInfo.Environment); err != nil {
		return workflow.NewFunctionResultError(err)
	}
	return workflow.NewFunctionResultSuccessWith(map[string]any{
		"credentialId": credentialID, "wabaId": c.wabaID, "phoneNumberId": c.phoneID, "displayPhoneNumber": c.display,
	}), nil
}

func (w *whatsapp) exchangeCode(ctx context.Context, c *connection, code, redirectURI string) error {
	query := url.Values{"client_id": {c.appID}, "client_secret": {c.appSecret}, "code": {code}}
	if redirectURI != "" {
		query.Set("redirect_uri", redirectURI)
	}
	var out struct {
		AccessToken string `json:"access_token"`
	}
	if err := w.api.get(ctx, "", w.api.endpoint(c.version, "oauth", "access_token"), query, &out); err != nil {
		return err
	}
	if out.AccessToken == "" {
		return errors.New("whatsapp connect: the code exchange returned no token")
	}
	c.token = out.AccessToken
	return nil
}

// findAccount reads the WhatsApp Business account the user shared from the token's granular
// scopes, when the session event did not give it.
func (w *whatsapp) findAccount(ctx context.Context, c *connection) error {
	if c.wabaID != "" {
		return nil
	}
	var out struct {
		Data struct {
			GranularScopes []struct {
				Scope     string   `json:"scope"`
				TargetIDs []string `json:"target_ids"`
			} `json:"granular_scopes"`
		} `json:"data"`
	}
	query := url.Values{"input_token": {c.token}, "access_token": {c.appID + "|" + c.appSecret}}
	if err := w.api.get(ctx, "", w.api.endpoint(c.version, "debug_token"), query, &out); err != nil {
		return err
	}
	for _, s := range out.Data.GranularScopes {
		if s.Scope == "whatsapp_business_management" && len(s.TargetIDs) > 0 {
			c.wabaID = s.TargetIDs[0]
			return nil
		}
	}
	return errors.New("whatsapp connect: the token gives access to no WhatsApp Business account")
}

func (w *whatsapp) findNumber(ctx context.Context, c *connection) error {
	var out struct {
		Data []struct {
			ID      string `json:"id"`
			Display string `json:"display_phone_number"`
		} `json:"data"`
	}
	if err := w.api.get(ctx, c.token, w.api.endpoint(c.version, c.wabaID, "phone_numbers"), nil, &out); err != nil {
		return err
	}
	for _, n := range out.Data {
		if c.phoneID == "" || n.ID == c.phoneID {
			c.phoneID, c.display = n.ID, n.Display
			return nil
		}
	}
	if c.phoneID != "" {
		return nil // the session event named a number the list does not show yet
	}
	return errors.New("whatsapp connect: the account has no phone number")
}
