# Deploying Fuse on Google Cloud

You will run Fuse on Cloud Run, with Cloud SQL for PostgreSQL and a Cloud Storage bucket.

**You need** a project with billing on, the [gcloud](https://docs.cloud.google.com/sdk/docs/install) command
signed in (`gcloud auth login`), and `openssl`. Cloud SQL and the Cloud Run instance are billed for as long as
they exist, also when no workflow runs ([price calculator](https://cloud.google.com/products/calculator)).

Run all the steps in the same terminal, since later ones use the variables of earlier ones.

## 1. Choose the names

Put your own project id in the first line.

```bash
export PROJECT_ID=my-project
export REGION=us-central1
export FUSE_VERSION=0.35.0
export BUCKET="$PROJECT_ID-fuse"

gcloud config set project "$PROJECT_ID"
gcloud services enable run.googleapis.com sqladmin.googleapis.com \
  secretmanager.googleapis.com storage.googleapis.com
```

## 2. Create the database

This takes a few minutes.

```bash
DB_PASSWORD=$(openssl rand -hex 24)

gcloud sql instances create fuse-db --database-version=POSTGRES_17 \
  --edition=ENTERPRISE --tier=db-g1-small --region="$REGION" \
  --storage-size=10 --backup-start-time=05:00
gcloud sql databases create fuse --instance=fuse-db
gcloud sql users create fuse --instance=fuse-db --password="$DB_PASSWORD"
```

## 3. Create the bucket and the identity of Fuse

Fuse runs as its own service account, which can only use this bucket and this database. Fuse talks to Cloud
Storage through its S3 compatible address, which needs an HMAC key.

```bash
export SA="fuse-engine@$PROJECT_ID.iam.gserviceaccount.com"

gcloud iam service-accounts create fuse-engine
gcloud storage buckets create "gs://$BUCKET" --location="$REGION" \
  --uniform-bucket-level-access --public-access-prevention

for ROLE in roles/storage.objectAdmin roles/storage.legacyBucketReader; do
  gcloud storage buckets add-iam-policy-binding "gs://$BUCKET" \
    --member="serviceAccount:$SA" --role="$ROLE"
done
gcloud projects add-iam-policy-binding "$PROJECT_ID" \
  --member="serviceAccount:$SA" --role=roles/cloudsql.client --condition=None

read -r HMAC_ID HMAC_SECRET <<< "$(gcloud storage hmac create "$SA" \
  --format='value(metadata.accessId,secret)')"
```

If the last command says that HMAC keys are not allowed, your organization has a policy against them
(`storage.restrictAuthTypes`). Ask its administrator for an exception for this project.

## 4. Save the secrets

```bash
ADMIN_KEY=$(openssl rand -hex 32)
CONNECTION="${PROJECT_ID}:${REGION}:fuse-db"

save_secret() {
  printf '%s' "$2" | gcloud secrets create "$1" --data-file=-
  gcloud secrets add-iam-policy-binding "$1" \
    --member="serviceAccount:$SA" --role=roles/secretmanager.secretAccessor
}
save_secret fuse-engine-db "postgres://fuse:$DB_PASSWORD@/fuse?host=/cloudsql/$CONNECTION"
save_secret fuse-engine-admin-key "$ADMIN_KEY"
save_secret fuse-engine-encryption-key "$(openssl rand -base64 32)"
save_secret fuse-engine-storage-key "$HMAC_SECRET"
```

## 5. Start Fuse

```bash
PROJECT_NUMBER=$(gcloud projects describe "$PROJECT_ID" --format='value(projectNumber)')
FUSE_URL="https://fuse-$PROJECT_NUMBER.$REGION.run.app"

cat > fuse-env.yaml <<EOF
DB_DRIVER: postgres
DB_MAX_OPEN_CONNS: "8"
OBJECT_STORE_DRIVER: s3
OBJECT_STORE_S3_ENDPOINT: https://storage.googleapis.com
OBJECT_STORE_S3_REGION: auto
OBJECT_STORE_S3_BUCKET: $BUCKET
OBJECT_STORE_S3_ACCESS_KEY: $HMAC_ID
HA_ENABLED: "true"
API_AUTH_ENABLED: "true"
SECRETS_DRIVER: postgres
EXECUTION_RETENTION: 720h
METRICS_ENDPOINT_ENABLED: "false"
SHUTDOWN_TIMEOUT: 8s
PUBLIC_URL: $FUSE_URL
EOF

gcloud run deploy fuse --image="docker.io/uranustechnologies/fuse:$FUSE_VERSION" \
  --region="$REGION" --service-account="$SA" --port=9090 \
  --command=/fuse --args=server,-l,info \
  --cpu=1 --memory=1Gi --no-cpu-throttling --min-instances=1 --max-instances=1 \
  --add-cloudsql-instances="$CONNECTION" \
  --env-vars-file=fuse-env.yaml \
  --set-secrets="DB_POSTGRES_DSN=fuse-engine-db:latest,API_AUTH_ADMIN_KEY=fuse-engine-admin-key:latest,SECRETS_ENCRYPTION_KEY=fuse-engine-encryption-key:latest,OBJECT_STORE_S3_SECRET_KEY=fuse-engine-storage-key:latest" \
  --startup-probe=httpGet.path=/readyz,httpGet.port=9090,periodSeconds=5,failureThreshold=24 \
  --liveness-probe=httpGet.path=/healthz,httpGet.port=9090,periodSeconds=30 \
  --allow-unauthenticated
```

What these flags do for Fuse:

- `--no-cpu-throttling` and `--min-instances=1` keep it working between requests. Without them schedules and
  timers stop.
- `--allow-unauthenticated` lets requests reach Fuse, which then asks for an API key. If your organization
  blocks public services, use `--no-invoker-iam-check` instead.
- `SHUTDOWN_TIMEOUT` is 8 seconds because Cloud Run stops a container 10 seconds after asking it to end.

## 6. Check it

Follow [check the deployment](README.md#check-the-deployment). `FUSE_URL` and `ADMIN_KEY` are already set.

Cloud Run keeps some addresses that end in `z` for itself, so from outside use `/health`, and not `/healthz`
or `/readyz`.

## Update

```bash
gcloud run services update fuse --region="$REGION" \
  --image=docker.io/uranustechnologies/fuse:NEW_VERSION
```

For a second replica, set `--max-instances=2 --min-instances=2`. `db-g1-small` accepts 50 connections, which
is [enough for two](README.md#more-than-one-replica).

## Problems

| What you see | What to do |
| --- | --- |
| The deploy fails and says the container did not start | Read the log: `gcloud run services logs read fuse --region="$REGION" --limit=50` |
| The log says `objectstore/s3: check bucket` | The HMAC key or a bucket role is wrong. New roles can take a few minutes to work |
| The log says `cloudsql` and `connection refused` or `no such file` | `--add-cloudsql-instances` and the address in `fuse-engine-db` must have the same `project:region:fuse-db` |
| `403` from Google before Fuse answers | The service is not public. See `--allow-unauthenticated` above |

## Delete everything

This also deletes the database, its backups and the files.

```bash
gcloud run services delete fuse --region="$REGION" --quiet
gcloud sql instances delete fuse-db --quiet
gcloud storage rm --recursive "gs://$BUCKET"
for NAME in db admin-key encryption-key storage-key; do
  gcloud secrets delete "fuse-engine-$NAME" --quiet
done
gcloud storage hmac update "$HMAC_ID" --deactivate
gcloud storage hmac delete "$HMAC_ID"
gcloud projects remove-iam-policy-binding "$PROJECT_ID" \
  --member="serviceAccount:$SA" --role=roles/cloudsql.client --condition=None
gcloud iam service-accounts delete "$SA" --quiet
rm fuse-env.yaml
```
