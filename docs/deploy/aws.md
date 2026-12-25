# Deploying Fuse on AWS

You will run Fuse on Amazon ECS Express Mode, which starts the container on Fargate and gives it a load
balancer and an HTTPS address. The database is RDS for PostgreSQL and the files go to S3. Fuse uses an IAM role,
so there are no access keys to create or rotate.

**You need** an AWS account with a default VPC, the [AWS CLI](https://docs.aws.amazon.com/cli/latest/userguide/getting-started-install.html)
version 2, up to date and signed in (`aws sts get-caller-identity` answers), `jq` and `openssl`. The container,
the load balancer and the database are billed for as long as they exist
([price calculator](https://calculator.aws)).

Run all the steps in the same terminal, since later ones use the variables of earlier ones.

## 1. Choose the names

```bash
export AWS_REGION=us-east-1
export FUSE_VERSION=0.35.0
ACCOUNT_ID=$(aws sts get-caller-identity --query Account --output text)
BUCKET="fuse-files-$ACCOUNT_ID-$AWS_REGION"
VPC_ID=$(aws ec2 describe-vpcs --filters Name=is-default,Values=true \
  --query 'Vpcs[0].VpcId' --output text)
echo "$VPC_ID"
```

If the last line prints `None`, the region has no default VPC. Create one with `aws ec2 create-default-vpc` and
run the step again.

## 2. Create the database

Two security groups: one for Fuse, and one for the database that only lets Fuse in.

```bash
APP_SG=$(aws ec2 create-security-group --group-name fuse-app \
  --description "Fuse containers" --vpc-id "$VPC_ID" --query GroupId --output text)
DB_SG=$(aws ec2 create-security-group --group-name fuse-db \
  --description "Fuse database" --vpc-id "$VPC_ID" --query GroupId --output text)
aws ec2 authorize-security-group-ingress --group-id "$DB_SG" \
  --protocol tcp --port 5432 --source-group "$APP_SG"

DB_PASSWORD=$(openssl rand -hex 24)
aws rds create-db-instance --db-instance-identifier fuse-db \
  --engine postgres --engine-version 17 --db-instance-class db.t4g.micro \
  --allocated-storage 20 --storage-type gp3 --storage-encrypted \
  --db-name fuse --master-username fuse --master-user-password "$DB_PASSWORD" \
  --vpc-security-group-ids "$DB_SG" --no-publicly-accessible \
  --backup-retention-period 7
```

It takes some minutes. This waits for it, then reads its address:

```bash
aws rds wait db-instance-available --db-instance-identifier fuse-db
DB_HOST=$(aws rds describe-db-instances --db-instance-identifier fuse-db \
  --query 'DBInstances[0].Endpoint.Address' --output text)
```

If your account is on the AWS Free plan and refuses 7 days of backups, use `--backup-retention-period 1`.

## 3. Create the bucket

New buckets are private.

```bash
if [ "$AWS_REGION" = us-east-1 ]; then
  aws s3api create-bucket --bucket "$BUCKET"
else
  aws s3api create-bucket --bucket "$BUCKET" \
    --create-bucket-configuration "LocationConstraint=$AWS_REGION"
fi
```

## 4. Save the secrets

```bash
ADMIN_KEY=$(openssl rand -hex 32)

save_secret() {
  aws secretsmanager create-secret --name "$1" --secret-string "$2" --query ARN --output text
}
DB_SECRET=$(save_secret fuse-engine/db "postgres://fuse:$DB_PASSWORD@$DB_HOST:5432/fuse?sslmode=require")
ADMIN_SECRET=$(save_secret fuse-engine/admin-key "$ADMIN_KEY")
ENCRYPTION_SECRET=$(save_secret fuse-engine/encryption-key "$(openssl rand -base64 32)")
```

## 5. Create the roles

Three roles, each with one job:

- `fuse-execution` lets ECS start the container and read the three secrets.
- `fuse-infrastructure` lets ECS create the load balancer and the certificate.
- `fuse-task` is the role Fuse itself uses. It can only read and write the bucket.

```bash
trust() {
  echo '{"Version": "2012-10-17", "Statement": [{"Effect": "Allow",
    "Principal": {"Service": "'"$1"'"}, "Action": "sts:AssumeRole"}]}'
}
aws iam create-role --role-name fuse-execution \
  --assume-role-policy-document "$(trust ecs-tasks.amazonaws.com)"
aws iam create-role --role-name fuse-infrastructure \
  --assume-role-policy-document "$(trust ecs.amazonaws.com)"
aws iam create-role --role-name fuse-task \
  --assume-role-policy-document "$(trust ecs-tasks.amazonaws.com)"

aws iam attach-role-policy --role-name fuse-execution \
  --policy-arn arn:aws:iam::aws:policy/service-role/AmazonECSTaskExecutionRolePolicy
aws iam attach-role-policy --role-name fuse-infrastructure \
  --policy-arn arn:aws:iam::aws:policy/service-role/AmazonECSInfrastructureRoleforExpressGatewayServices

aws iam put-role-policy --role-name fuse-execution --policy-name secrets \
  --policy-document '{"Version": "2012-10-17", "Statement": [{"Effect": "Allow",
    "Action": "secretsmanager:GetSecretValue",
    "Resource": ["'"$DB_SECRET"'", "'"$ADMIN_SECRET"'", "'"$ENCRYPTION_SECRET"'"]}]}'
aws iam put-role-policy --role-name fuse-task --policy-name files \
  --policy-document '{"Version": "2012-10-17", "Statement": [
    {"Effect": "Allow", "Action": "s3:ListBucket", "Resource": "arn:aws:s3:::'"$BUCKET"'"},
    {"Effect": "Allow",
     "Action": ["s3:GetObject", "s3:PutObject", "s3:DeleteObject", "s3:AbortMultipartUpload"],
     "Resource": "arn:aws:s3:::'"$BUCKET"'/*"}]}'
```

## 6. Start Fuse

Describe the container in a file. It holds the addresses of the secrets, not their values.

```bash
cat > fuse-container.json <<EOF
{
  "image": "docker.io/uranustechnologies/fuse:$FUSE_VERSION",
  "containerPort": 9090,
  "command": ["/fuse", "server", "-l", "info"],
  "environment": [
    {"name": "DB_DRIVER", "value": "postgres"},
    {"name": "DB_MAX_OPEN_CONNS", "value": "8"},
    {"name": "OBJECT_STORE_DRIVER", "value": "s3"},
    {"name": "OBJECT_STORE_S3_BUCKET", "value": "$BUCKET"},
    {"name": "OBJECT_STORE_S3_REGION", "value": "$AWS_REGION"},
    {"name": "HA_ENABLED", "value": "true"},
    {"name": "API_AUTH_ENABLED", "value": "true"},
    {"name": "SECRETS_DRIVER", "value": "postgres"},
    {"name": "EXECUTION_RETENTION", "value": "720h"},
    {"name": "METRICS_ENDPOINT_ENABLED", "value": "false"},
    {"name": "SHUTDOWN_TIMEOUT", "value": "25s"}
  ],
  "secrets": [
    {"name": "DB_POSTGRES_DSN", "valueFrom": "$DB_SECRET"},
    {"name": "API_AUTH_ADMIN_KEY", "valueFrom": "$ADMIN_SECRET"},
    {"name": "SECRETS_ENCRYPTION_KEY", "valueFrom": "$ENCRYPTION_SECRET"}
  ]
}
EOF

SERVICE_ARN=$(aws ecs create-express-gateway-service --service-name fuse \
  --execution-role-arn "arn:aws:iam::${ACCOUNT_ID}:role/fuse-execution" \
  --infrastructure-role-arn "arn:aws:iam::${ACCOUNT_ID}:role/fuse-infrastructure" \
  --task-role-arn "arn:aws:iam::${ACCOUNT_ID}:role/fuse-task" \
  --primary-container file://fuse-container.json \
  --network-configuration "securityGroups=$APP_SG" \
  --health-check-path /readyz \
  --scaling-target minTaskCount=1,maxTaskCount=1 \
  --query service.serviceArn --output text)
echo "$SERVICE_ARN"
```

New roles take a moment to work. If the command says it cannot assume a role, wait a minute and run it again.

Follow the start, which takes some minutes, and stop with `Ctrl+C` when everything is active:

```bash
aws ecs monitor-express-gateway-service --service-arn "$SERVICE_ARN"
```

## 7. Tell Fuse its address

AWS picks the address, so Fuse learns it now:

```bash
FUSE_URL="https://$(aws ecs describe-express-gateway-service --service-arn "$SERVICE_ARN" \
  --query 'service.activeConfigurations[0].ingressPaths[0].endpoint' --output text | sed 's|^https://||')"
echo "$FUSE_URL"

jq --arg url "$FUSE_URL" '.environment += [{"name": "PUBLIC_URL", "value": $url}]' \
  fuse-container.json > fuse-container.new.json && mv fuse-container.new.json fuse-container.json
aws ecs update-express-gateway-service --service-arn "$SERVICE_ARN" \
  --primary-container file://fuse-container.json
```

## 8. Check it

Follow [check the deployment](README.md#check-the-deployment). `FUSE_URL` and `ADMIN_KEY` are already set.

## Update

Change the version in `image` in `fuse-container.json`, then:

```bash
aws ecs update-express-gateway-service --service-arn "$SERVICE_ARN" \
  --primary-container file://fuse-container.json
```

For a second replica, add `--scaling-target minTaskCount=2,maxTaskCount=2`
([connections it needs](README.md#more-than-one-replica)).

## Let workflows use AWS

The role above is only for Fuse's own files. For the S3, SQS and SNS steps, the SQS trigger, secrets kept in
AWS, or Fuse on EKS and EC2, see [running on AWS with a role](../DEPLOYMENT.md#running-on-aws-with-a-role).

## Problems

| What you see | What to do |
| --- | --- |
| The service never becomes active | Read the log: `aws logs tail /aws/ecs/default/fuse --since 30m`. The group name can end with a suffix: `aws logs describe-log-groups --log-group-name-prefix /aws/ecs/default/fuse` |
| The log says `objectstore/s3: check bucket` and `Access Denied` | The role in `--task-role-arn` misses the permissions of step 5. It is easy to mix it up with the execution role |
| The log shows a timeout to port 5432 | The service is not in the `fuse-app` security group |
| No log at all, and the task stops at once | ECS could not read a secret or download the image. The reason is in the stopped task, in the ECS console |

## Delete everything

This also deletes the database, its backups and the files.

```bash
aws ecs delete-express-gateway-service --service-arn "$SERVICE_ARN" --monitor-resources
aws rds delete-db-instance --db-instance-identifier fuse-db \
  --skip-final-snapshot --delete-automated-backups
aws rds wait db-instance-deleted --db-instance-identifier fuse-db
aws ec2 delete-security-group --group-id "$DB_SG"
aws ec2 delete-security-group --group-id "$APP_SG"
aws s3 rb "s3://$BUCKET" --force
for NAME in db admin-key encryption-key; do
  aws secretsmanager delete-secret --secret-id "fuse-engine/$NAME" --force-delete-without-recovery
done
aws iam delete-role-policy --role-name fuse-execution --policy-name secrets
aws iam delete-role-policy --role-name fuse-task --policy-name files
aws iam detach-role-policy --role-name fuse-execution \
  --policy-arn arn:aws:iam::aws:policy/service-role/AmazonECSTaskExecutionRolePolicy
aws iam detach-role-policy --role-name fuse-infrastructure \
  --policy-arn arn:aws:iam::aws:policy/service-role/AmazonECSInfrastructureRoleforExpressGatewayServices
for ROLE in fuse-execution fuse-infrastructure fuse-task; do
  aws iam delete-role --role-name "$ROLE"
done
rm fuse-container.json
```
