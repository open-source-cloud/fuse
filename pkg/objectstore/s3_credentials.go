package objectstore

import (
	"context"
	"errors"
	"fmt"

	"github.com/aws/aws-sdk-go-v2/aws"
	awsconfig "github.com/aws/aws-sdk-go-v2/config"
	"github.com/minio/minio-go/v7/pkg/credentials"
)

// s3Credentials returns the keys of cfg or, without them, the identity the AWS SDK finds: AWS_*
// variables, the role of an ECS task, an EKS service account or an EC2 instance.
func s3Credentials(ctx context.Context, cfg S3Config) (*credentials.Credentials, error) {
	if (cfg.AccessKey == "") != (cfg.SecretKey == "") {
		return nil, errors.New("objectstore/s3: set both the access key and the secret key, or neither to use the AWS role of the server")
	}
	if cfg.AccessKey != "" {
		return credentials.NewStaticV4(cfg.AccessKey, cfg.SecretKey, cfg.SessionToken), nil
	}
	awsCfg, err := awsconfig.LoadDefaultConfig(ctx, awsconfig.WithRegion(cfg.Region))
	if err != nil {
		return nil, fmt.Errorf("objectstore/s3: load the AWS identity: %w", err)
	}
	return credentials.New(awsIdentity{awsCfg.Credentials}), nil
}

// awsIdentity gives minio-go the credentials of the AWS SDK.
type awsIdentity struct {
	provider aws.CredentialsProvider
}

// IsExpired is always true: the SDK provider already caches the credentials and renews them before
// they expire, so it is asked at every request.
func (awsIdentity) IsExpired() bool { return true }

// Retrieve implements credentials.Provider.
func (a awsIdentity) Retrieve() (credentials.Value, error) {
	return a.RetrieveWithCredContext(nil)
}

// RetrieveWithCredContext implements credentials.Provider.
func (a awsIdentity) RetrieveWithCredContext(cc *credentials.CredContext) (credentials.Value, error) {
	ctx := context.Background()
	if cc != nil && cc.Context != nil {
		ctx = cc.Context
	}
	creds, err := a.provider.Retrieve(ctx)
	if err != nil {
		return credentials.Value{}, fmt.Errorf("no access key is set and no AWS role was found: %w", err)
	}
	return credentials.Value{
		AccessKeyID: creds.AccessKeyID, SecretAccessKey: creds.SecretAccessKey, SessionToken: creds.SessionToken,
		Expiration: creds.Expires, SignerType: credentials.SignatureV4,
	}, nil
}
