# Deploying Fuse on DigitalOcean

You will run Fuse on App Platform, with a managed PostgreSQL and a Spaces bucket.

**You need** a DigitalOcean account, the [doctl](https://docs.digitalocean.com/reference/doctl/how-to/install/)
command signed in (`doctl auth init`), and `openssl`. The app, the database and the Spaces subscription are
billed for as long as they exist ([prices](https://www.digitalocean.com/pricing)).

Run all the steps in the same terminal, since later ones use the variables of earlier ones.

## 1. Create the bucket

In the control panel, open [Spaces Object Storage](https://cloud.digitalocean.com/spaces) and create a bucket
in New York (`nyc3`), with file listing restricted. Its name must be free in the whole region, so pick your
own, and put it in the first line here:

```bash
export BUCKET=my-fuse-files
export FUSE_VERSION=0.35.0

doctl spaces keys create fuse --grants "bucket=$BUCKET;permission=readwrite"
```

The key is shown only once. Copy the two values:

```bash
SPACES_KEY=...
SPACES_SECRET=...
```

## 2. Create the database

This takes a few minutes.

```bash
doctl databases create fuse-db --engine pg --version 17 \
  --region nyc3 --size db-s-1vcpu-1gb --num-nodes 1 --wait
DB_ID=$(doctl databases list --format ID,Name --no-header | awk '$2 == "fuse-db" {print $1}')
doctl databases db create "$DB_ID" fuse
```

The app connects with the user `doadmin`, which owns that database.

## 3. Write the app

```bash
ADMIN_KEY=$(openssl rand -hex 32)

cat > fuse-app.yaml <<EOF
name: fuse
region: nyc
databases:
  - name: db
    engine: PG
    production: true
    cluster_name: fuse-db
    db_name: fuse
    db_user: doadmin
services:
  - name: fuse
    image:
      registry_type: DOCKER_HUB
      registry: uranustechnologies
      repository: fuse
      tag: "$FUSE_VERSION"
    run_command: /fuse server -l info
    http_port: 9090
    instance_count: 1
    instance_size_slug: apps-s-1vcpu-1gb
    health_check:
      http_path: /readyz
      initial_delay_seconds: 10
      period_seconds: 10
      failure_threshold: 9
    liveness_health_check:
      http_path: /healthz
      period_seconds: 30
      failure_threshold: 3
    termination:
      grace_period_seconds: 40
    envs:
      - {key: DB_DRIVER, value: postgres}
      - {key: DB_POSTGRES_DSN, value: "\${db.DATABASE_URL}"}
      - {key: DB_MAX_OPEN_CONNS, value: "8"}
      - {key: OBJECT_STORE_DRIVER, value: s3}
      - {key: OBJECT_STORE_S3_ENDPOINT, value: "https://nyc3.digitaloceanspaces.com"}
      - {key: OBJECT_STORE_S3_REGION, value: us-east-1}
      - {key: OBJECT_STORE_S3_BUCKET, value: "$BUCKET"}
      - {key: OBJECT_STORE_S3_ACCESS_KEY, value: "$SPACES_KEY", type: SECRET}
      - {key: OBJECT_STORE_S3_SECRET_KEY, value: "$SPACES_SECRET", type: SECRET}
      - {key: HA_ENABLED, value: "true"}
      - {key: API_AUTH_ENABLED, value: "true"}
      - {key: API_AUTH_ADMIN_KEY, value: "$ADMIN_KEY", type: SECRET}
      - {key: SECRETS_DRIVER, value: postgres}
      - {key: SECRETS_ENCRYPTION_KEY, value: "$(openssl rand -base64 32)", type: SECRET}
      - {key: EXECUTION_RETENTION, value: 720h}
      - {key: METRICS_ENDPOINT_ENABLED, value: "false"}
      - {key: PUBLIC_URL, value: "\${APP_URL}"}
EOF

doctl apps spec validate fuse-app.yaml > /dev/null && echo "the file is valid"
```

App Platform fills `${db.DATABASE_URL}` and `${APP_URL}` by itself. The region of Spaces really is
`us-east-1` for every data center: only the endpoint changes.

The file has your secrets in plain text. Keep it out of git, and delete it once you saved
`SECRETS_ENCRYPTION_KEY` somewhere safe. DigitalOcean encrypts them when it receives the file.

## 4. Start Fuse

```bash
doctl apps create --spec fuse-app.yaml --wait
APP_ID=$(doctl apps list --format ID,Spec.Name --no-header | awk '$2 == "fuse" {print $1}')
FUSE_URL=$(doctl apps get "$APP_ID" --format DefaultIngress --no-header)
echo "$FUSE_URL"
```

## 5. Close the database to everyone else

The database starts open to any address that has the password. Allow only the app:

```bash
doctl databases firewalls append "$DB_ID" --rule "app:$APP_ID"
```

## 6. Check it

Follow [check the deployment](README.md#check-the-deployment). `FUSE_URL` and `ADMIN_KEY` are already set.

## Update

Read the app back and change the version in `tag`. The file that comes back has the secrets encrypted, and App
Platform accepts them like that.

```bash
doctl apps spec get "$APP_ID" > fuse-app.yaml
```

After the edit:

```bash
doctl apps update "$APP_ID" --spec fuse-app.yaml --wait
```

A second replica needs a bigger database: `db-s-1vcpu-1gb` accepts 22 connections, enough for one replica, and
[two need 36](README.md#more-than-one-replica). The 2 GB size accepts 47. Resize it, then set
`instance_count: 2`.

## Problems

| What you see | What to do |
| --- | --- |
| The deploy fails its health check | Read the log: `doctl apps logs "$APP_ID" fuse --type run` |
| The log says `objectstore/s3: check bucket` | The bucket name, its region in the endpoint, or the Spaces key is wrong |
| The log says `remaining connection slots are reserved` | Too many replicas or a high `DB_MAX_OPEN_CONNS` for this database |
| The log says `permission denied for schema public` | `db_user` is not the owner of the database. Use `doadmin` |

## Delete everything

This also deletes the database and its backups.

```bash
doctl apps delete "$APP_ID" --force
doctl databases delete "$DB_ID" --force
doctl spaces keys delete "$SPACES_KEY"
```

Delete the bucket in the control panel.
