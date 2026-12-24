package workflow

// Locations of an HTTPParameter or an apiKey HTTPAuth in the request.
const (
	HTTPInPath   = "path"
	HTTPInQuery  = "query"
	HTTPInHeader = "header"
	HTTPInCookie = "cookie"
)

// Schemes of an HTTPAuth.
const (
	// HTTPAuthBearer sends the input as "Authorization: Bearer <value>".
	HTTPAuthBearer = "bearer"
	// HTTPAuthBasic sends the input, "user:password", as HTTP basic auth.
	HTTPAuthBasic = "basic"
	// HTTPAuthAPIKey sends the input as-is in the header, query parameter or cookie Name.
	HTTPAuthAPIKey = "apiKey"
	// HTTPAuthClientCredentials trades the input, "client_id:client_secret", for an access token at
	// TokenURL (OAuth 2.0 client credentials) and sends that as a bearer token.
	HTTPAuthClientCredentials = "oauth2ClientCredentials" //nolint:gosec // the name of a scheme, not a credential
)

type (
	// HTTPOperation describes one HTTP call of a transport.REST function: where it goes and
	// which function inputs fill each part of the request.
	HTTPOperation struct {
		// BaseURL is the API's server URL. A node can override it with the "baseUrl" input.
		BaseURL string `json:"baseUrl,omitempty"`
		Method  string `json:"method" validate:"required"`
		// Path is a template such as /pets/{petId}; each {name} is a path HTTPParameter.
		Path       string           `json:"path" validate:"required"`
		Parameters []HTTPParameter  `json:"parameters,omitempty" validate:"dive"`
		Body       *HTTPRequestBody `json:"body,omitempty"`
		Auth       []HTTPAuth       `json:"auth,omitempty" validate:"dive"`
	}

	// HTTPParameter maps the function input Input to the request parameter Name in In.
	HTTPParameter struct {
		Input string `json:"input" validate:"required"`
		Name  string `json:"name" validate:"required"`
		In    string `json:"in" validate:"required,oneof=path query header cookie"`
		// Explode sends an array query value as repeated keys instead of one comma-separated value.
		Explode bool `json:"explode,omitempty"`
	}

	// HTTPRequestBody describes the request body. Either Input holds the whole body, or each of
	// Fields fills one top-level property of a JSON or form object.
	HTTPRequestBody struct {
		ContentType string          `json:"contentType" validate:"required"`
		Input       string          `json:"input,omitempty"`
		Fields      []HTTPBodyField `json:"fields,omitempty" validate:"dive"`
		// File is true when Input is a file to send as the body: a file key, or an object with
		// file, content or contentBase64.
		File bool `json:"file,omitempty"`
	}

	// HTTPBodyField maps the function input Input to the body property Name.
	HTTPBodyField struct {
		Input string `json:"input" validate:"required"`
		Name  string `json:"name" validate:"required"`
		// File is true for a file part of a multipart body, given as in HTTPRequestBody.File.
		File bool `json:"file,omitempty"`
	}

	// HTTPAuth sends the function input Input as a credential. Nodes usually fill it with a
	// {{credential:ID.FIELD}} reference, so the value never appears in the schema.
	HTTPAuth struct {
		Input  string `json:"input" validate:"required"`
		Scheme string `json:"scheme" validate:"required,oneof=bearer basic apiKey oauth2ClientCredentials"`
		// In and Name place an apiKey credential; unused for the other schemes.
		In   string `json:"in,omitempty"`
		Name string `json:"name,omitempty"`
		// TokenURL and Scopes are for oauth2ClientCredentials. TokenURL may be relative to the base URL.
		TokenURL string   `json:"tokenUrl,omitempty" validate:"required_if=Scheme oauth2ClientCredentials"`
		Scopes   []string `json:"scopes,omitempty"`
	}
)
