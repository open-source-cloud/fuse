package secretstore

import (
	"context"
	"errors"
	"fmt"

	"github.com/aws/aws-sdk-go-v2/aws"
	awsconfig "github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/service/secretsmanager"
	smtypes "github.com/aws/aws-sdk-go-v2/service/secretsmanager/types"
	"github.com/aws/aws-sdk-go-v2/service/ssm"
	ssmtypes "github.com/aws/aws-sdk-go-v2/service/ssm/types"

	"github.com/open-source-cloud/fuse/pkg/secrets"
)

// loadAWS reads the region, the identity (IAM role, workload identity or keys) and the endpoint the
// way every AWS SDK does.
func loadAWS(ctx context.Context) (aws.Config, error) {
	cfg, err := awsconfig.LoadDefaultConfig(ctx)
	if err != nil {
		return aws.Config{}, fmt.Errorf("aws: %w", err)
	}
	if cfg.Region == "" {
		return aws.Config{}, errors.New("aws: set AWS_REGION")
	}
	return cfg, nil
}

// NewAWSSecretsManager reads secrets from AWS Secrets Manager.
func NewAWSSecretsManager(ctx context.Context, prefix string) (secrets.SecretStore, error) {
	cfg, err := loadAWS(ctx)
	if err != nil {
		return nil, err
	}
	client := secretsmanager.NewFromConfig(cfg)
	return &cloudStore{
		cloud: "aws secrets manager", prefix: prefix, entryName: pathName,
		read: func(ctx context.Context, entry string) (string, error) {
			out, err := client.GetSecretValue(ctx, &secretsmanager.GetSecretValueInput{SecretId: &entry})
			var missing *smtypes.ResourceNotFoundException
			if errors.As(err, &missing) {
				return "", errNoEntry
			}
			if err != nil {
				return "", err
			}
			if out.SecretString == nil {
				return string(out.SecretBinary), nil
			}
			return *out.SecretString, nil
		},
	}, nil
}

// NewAWSParameterStore reads secrets from AWS Systems Manager Parameter Store.
func NewAWSParameterStore(ctx context.Context, prefix string) (secrets.SecretStore, error) {
	cfg, err := loadAWS(ctx)
	if err != nil {
		return nil, err
	}
	client := ssm.NewFromConfig(cfg)
	return &cloudStore{
		cloud: "aws parameter store", prefix: "/" + prefix, entryName: pathName, fieldEntries: true,
		read: func(ctx context.Context, entry string) (string, error) {
			out, err := client.GetParameter(ctx, &ssm.GetParameterInput{Name: &entry, WithDecryption: aws.Bool(true)})
			var missing *ssmtypes.ParameterNotFound
			if errors.As(err, &missing) {
				return "", errNoEntry
			}
			if err != nil {
				return "", err
			}
			return aws.ToString(out.Parameter.Value), nil
		},
	}, nil
}
