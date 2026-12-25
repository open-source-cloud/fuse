package di

import (
	"cmp"
	"context"

	"github.com/open-source-cloud/fuse/internal/app/config"
	"github.com/open-source-cloud/fuse/pkg/objectstore"
	"github.com/rs/zerolog/log"
	"go.uber.org/fx"
)

// ObjectStoreModule provides the pluggable object store based on OBJECT_STORE_DRIVER.
var ObjectStoreModule = fx.Module(
	"objectstore",
	fx.Provide(provideObjectStore),
)

func provideObjectStore(cfg *config.Config) (objectstore.ObjectStore, error) {
	switch cfg.ObjectStore.Driver {
	case "filesystem":
		log.Info().Str("path", cfg.ObjectStore.FSBasePath).Msg("using filesystem object store")
		return objectstore.NewFilesystemObjectStore(cfg.ObjectStore.FSBasePath)

	case "s3":
		s3 := s3Config(cfg.ObjectStore)
		log.Info().
			Str("bucket", s3.Bucket).
			Str("endpoint", s3.Endpoint).
			Msg("using S3 object store")
		return objectstore.NewS3ObjectStore(context.Background(), s3)

	default: // "memory"
		if cfg.Database.Driver == config.DBDriverPostgres || cfg.Database.Driver == config.DBDriverMySQL {
			log.Error().Msg("OBJECT_STORE_DRIVER is memory: workflow and package definitions are lost at " +
				"every restart, while the database keeps their rows. Set it to s3 or filesystem")
		}
		log.Debug().Msg("using memory object store")
		return objectstore.NewMemoryObjectStore(), nil
	}
}

// s3Config fills what OBJECT_STORE_S3_* leaves unset with the bucket the platform attached.
func s3Config(c config.ObjectStoreConfig) objectstore.S3Config {
	s3 := objectstore.S3Config{
		Endpoint:   cmp.Or(c.S3Endpoint, c.Platform.Endpoint),
		Bucket:     cmp.Or(c.S3Bucket, c.Platform.Bucket, "fuse-data"),
		Region:     cmp.Or(c.S3Region, c.Platform.Region, c.Platform.AWSRegion, "us-east-1"),
		AccessKey:  cmp.Or(c.S3AccessKey, c.Platform.AccessKey),
		SecretKey:  cmp.Or(c.S3SecretKey, c.Platform.SecretKey),
		UseSSL:     c.S3UseSSL,
		RejectHTML: c.S3RejectHTML,
	}
	if c.S3AccessKey == "" {
		s3.SessionToken = c.Platform.SessionToken
	}
	return s3
}
