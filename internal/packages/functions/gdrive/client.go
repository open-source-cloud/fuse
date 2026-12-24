package gdrive

import (
	"context"
	"errors"
	"fmt"
	"net/http"

	"github.com/open-source-cloud/fuse/internal/packages/files"
	"github.com/open-source-cloud/fuse/pkg/workflow"
	"golang.org/x/oauth2"
	"golang.org/x/oauth2/google"
	"google.golang.org/api/drive/v3"
	"google.golang.org/api/option"
)

const (
	readScope  = drive.DriveReadonlyScope
	writeScope = drive.DriveScope
)

var (
	// ErrCredentialsRequired is returned when a node has no complete credential. The server's own
	// Google identity is never used.
	ErrCredentialsRequired = errors.New("credentials are required: map serviceAccountJson, or clientId, clientSecret and refreshToken, from a credential")
	// ErrBadServiceAccount is returned when serviceAccountJson is not a service account key
	ErrBadServiceAccount = errors.New("serviceAccountJson is not a service account key")
)

// call is one function run with an open client
type call struct {
	ctx   context.Context
	drive *drive.Service
	input *workflow.FunctionInput
	files *files.Store
}

type operation func(c *call) (map[string]any, error)

func (d *drivePkg) run(scope string, op operation) workflow.Function {
	return func(execInfo *workflow.ExecutionInfo) (workflow.FunctionResult, error) {
		ctx, cancel := context.WithTimeout(execInfo.Context(), d.opts.Timeout)
		defer cancel()
		service, err := d.open(ctx, execInfo.Input, scope)
		if err != nil {
			return workflow.NewFunctionResultError(err)
		}
		out, err := op(&call{ctx: ctx, drive: service, input: execInfo.Input, files: d.files})
		if err != nil {
			return workflow.NewFunctionResultError(err)
		}
		return workflow.NewFunctionResultSuccessWith(out), nil
	}
}

func (d *drivePkg) open(ctx context.Context, input *workflow.FunctionInput, scope string) (*drive.Service, error) {
	client, err := d.httpClient(ctx, input, scope)
	if err != nil {
		return nil, err
	}
	opts := []option.ClientOption{option.WithHTTPClient(client)}
	if d.opts.Endpoint != "" {
		opts = append(opts, option.WithEndpoint(d.opts.Endpoint))
	}
	service, err := drive.NewService(ctx, opts...)
	if err != nil {
		return nil, fmt.Errorf("drive client: %w", err)
	}
	return service, nil
}

func (d *drivePkg) httpClient(ctx context.Context, input *workflow.FunctionInput, scope string) (*http.Client, error) {
	tokenURL := d.opts.TokenURL
	if tokenURL == "" {
		tokenURL = google.JWTTokenURL
	}
	if key := input.GetStr("serviceAccountJson"); key != "" {
		config, err := google.JWTConfigFromJSON([]byte(key), scope)
		if err != nil {
			// The parse error can quote the key.
			return nil, ErrBadServiceAccount
		}
		config.Subject = input.GetStr("subject")
		// The key file names its own token address. Only Google's is used.
		config.TokenURL = tokenURL
		return config.Client(ctx), nil
	}
	id, secret, refresh := input.GetStr("clientId"), input.GetStr("clientSecret"), input.GetStr("refreshToken")
	if id == "" || secret == "" || refresh == "" {
		return nil, ErrCredentialsRequired
	}
	endpoint := google.Endpoint
	endpoint.TokenURL = tokenURL
	config := &oauth2.Config{ClientID: id, ClientSecret: secret, Endpoint: endpoint}
	return config.Client(ctx, &oauth2.Token{RefreshToken: refresh}), nil
}
