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
	}

	// HTTPBodyField maps the function input Input to the body property Name.
	HTTPBodyField struct {
		Input string `json:"input" validate:"required"`
		Name  string `json:"name" validate:"required"`
	}

	// HTTPAuth sends the function input Input as a credential. Nodes usually fill it with a
	// {{credential:ID.FIELD}} reference, so the value never appears in the schema.
	HTTPAuth struct {
		Input  string `json:"input" validate:"required"`
		Scheme string `json:"scheme" validate:"required,oneof=bearer basic apiKey"`
		// In and Name place an apiKey credential; unused for bearer and basic.
		In   string `json:"in,omitempty"`
		Name string `json:"name,omitempty"`
	}
)
