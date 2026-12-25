package di

import (
	"testing"

	"github.com/caarlos0/env/v11"
	"github.com/open-source-cloud/fuse/internal/app/config"
	"github.com/open-source-cloud/fuse/pkg/objectstore"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestS3Config(t *testing.T) {
	platform := map[string]string{
		"AWS_BUCKET": "attached", "AWS_ENDPOINT": "https://r2.example.com", "AWS_DEFAULT_REGION": "auto",
		"AWS_ACCESS_KEY_ID": "platform-key", "AWS_SECRET_ACCESS_KEY": "platform$secret",
	}
	explicit := map[string]string{
		"OBJECT_STORE_S3_BUCKET": "own", "OBJECT_STORE_S3_ENDPOINT": "localhost:9000", "OBJECT_STORE_S3_REGION": "sa-east-1",
		"OBJECT_STORE_S3_ACCESS_KEY": "own-key", "OBJECT_STORE_S3_SECRET_KEY": "own$secret", "OBJECT_STORE_S3_REJECT_HTML": "true",
	}
	temporary := map[string]string{"AWS_ACCESS_KEY_ID": "ASIA", "AWS_SECRET_ACCESS_KEY": "s", "AWS_SESSION_TOKEN": "t"}
	own := objectstore.S3Config{Bucket: "own", Endpoint: "localhost:9000", Region: "sa-east-1", AccessKey: "own-key", SecretKey: "own$secret", RejectHTML: true}
	tests := []struct {
		name string
		envs []map[string]string
		want objectstore.S3Config
	}{
		{name: "defaults", want: objectstore.S3Config{Bucket: "fuse-data", Region: "us-east-1"}},
		{name: "attached bucket", envs: []map[string]string{platform}, want: objectstore.S3Config{
			Bucket: "attached", Endpoint: "https://r2.example.com", Region: "auto", AccessKey: "platform-key", SecretKey: "platform$secret",
		}},
		{name: "AWS container with a role", envs: []map[string]string{{"AWS_REGION": "eu-west-1"}}, want: objectstore.S3Config{
			Bucket: "fuse-data", Region: "eu-west-1",
		}},
		{name: "temporary keys", envs: []map[string]string{temporary}, want: objectstore.S3Config{
			Bucket: "fuse-data", Region: "us-east-1", AccessKey: "ASIA", SecretKey: "s", SessionToken: "t",
		}},
		{name: "own keys leave the session token out", envs: []map[string]string{temporary, explicit}, want: own},
		{name: "own settings win", envs: []map[string]string{platform, explicit}, want: own},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			for _, vars := range []map[string]string{platform, explicit, temporary, {"AWS_REGION": ""}} {
				for name := range vars {
					t.Setenv(name, "")
				}
			}
			for _, vars := range tt.envs {
				for name, value := range vars {
					t.Setenv(name, value)
				}
			}
			var c config.ObjectStoreConfig
			require.NoError(t, env.Parse(&c))

			assert.Equal(t, tt.want, s3Config(c))
		})
	}
}
