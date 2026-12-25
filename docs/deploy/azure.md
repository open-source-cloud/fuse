# Deploying Fuse on Azure

You will run Fuse on Azure Container Apps, with Azure Database for PostgreSQL. Azure's own object storage does
not speak S3, the protocol Fuse uses, so the files go to an Azure Files share mounted in the container.

**You need** an Azure subscription, the [Azure CLI](https://learn.microsoft.com/cli/azure/install-azure-cli),
up to date and signed in (`az login`), and `openssl`. The container, the database and the storage are billed
for as long as they exist ([price calculator](https://azure.microsoft.com/pricing/calculator/)).

Run all the steps in the same terminal, since later ones use the variables of earlier ones.

## 1. Choose the names

The names of the database and of the storage must be free in all of Azure, so they get a random ending.

```bash
export LOCATION=eastus2
export FUSE_VERSION=0.35.0
SUFFIX=$(openssl rand -hex 4)
DB_SERVER="fuse-db-$SUFFIX"
STORAGE="fusefiles$SUFFIX"

for SERVICE in Microsoft.App Microsoft.OperationalInsights Microsoft.DBforPostgreSQL Microsoft.Storage; do
  az provider register --namespace "$SERVICE" --wait
done
az group create --name fuse --location "$LOCATION"
```

## 2. Create the database

This takes a few minutes.

```bash
DB_PASSWORD="Fz1$(openssl rand -hex 24)"

az postgres flexible-server create --resource-group fuse --name "$DB_SERVER" \
  --location "$LOCATION" --version 17 --tier Burstable --sku-name Standard_B1ms \
  --storage-size 32 --admin-user fuse --admin-password "$DB_PASSWORD" \
  --public-access 0.0.0.0 --yes
az postgres flexible-server db create --resource-group fuse \
  --server-name "$DB_SERVER" --name fuse
```

`--public-access 0.0.0.0` accepts connections from inside Azure and refuses the rest of the internet. That
includes other customers of Azure, who would still need the password. For real use, put the database and the
Container Apps environment in a [private network](https://learn.microsoft.com/azure/postgresql/network/concepts-networking-private).

## 3. Create the file share

```bash
az storage account create --resource-group fuse --name "$STORAGE" --location "$LOCATION" \
  --sku Standard_LRS --kind StorageV2 --min-tls-version TLS1_2 --allow-blob-public-access false
az storage share-rm create --resource-group fuse --storage-account "$STORAGE" \
  --name fuse --quota 100
STORAGE_KEY=$(az storage account keys list --resource-group fuse --account-name "$STORAGE" \
  --query '[0].value' --output tsv)
```

## 4. Create the environment and connect the share

```bash
az containerapp env create --resource-group fuse --name fuse-env --location "$LOCATION"
az containerapp env storage set --resource-group fuse --name fuse-env \
  --storage-name files --access-mode ReadWrite \
  --azure-file-account-name "$STORAGE" --azure-file-account-key "$STORAGE_KEY" \
  --azure-file-share-name fuse

ENVIRONMENT_ID=$(az containerapp env show --resource-group fuse --name fuse-env \
  --query id --output tsv)
FUSE_URL="https://fuse.$(az containerapp env show --resource-group fuse --name fuse-env \
  --query properties.defaultDomain --output tsv)"
```

## 5. Start Fuse

```bash
ADMIN_KEY=$(openssl rand -hex 32)

cat > fuse-app.yaml <<EOF
properties:
  managedEnvironmentId: $ENVIRONMENT_ID
  configuration:
    activeRevisionsMode: Single
    ingress:
      external: true
      targetPort: 9090
      transport: auto
    secrets:
      - name: db
        value: "postgres://fuse:$DB_PASSWORD@$DB_SERVER.postgres.database.azure.com:5432/fuse?sslmode=require"
      - name: admin-key
        value: "$ADMIN_KEY"
      - name: encryption-key
        value: "$(openssl rand -base64 32)"
  template:
    terminationGracePeriodSeconds: 40
    containers:
      - name: fuse
        image: docker.io/uranustechnologies/fuse:$FUSE_VERSION
        command: ["/fuse"]
        args: ["server", "-l", "info"]
        resources:
          cpu: 0.5
          memory: 1Gi
        env:
          - {name: DB_DRIVER, value: postgres}
          - {name: DB_POSTGRES_DSN, secretRef: db}
          - {name: DB_MAX_OPEN_CONNS, value: "8"}
          - {name: OBJECT_STORE_DRIVER, value: filesystem}
          - {name: OBJECT_STORE_FS_BASE_PATH, value: /data/fuse}
          - {name: HA_ENABLED, value: "true"}
          - {name: API_AUTH_ENABLED, value: "true"}
          - {name: API_AUTH_ADMIN_KEY, secretRef: admin-key}
          - {name: SECRETS_DRIVER, value: postgres}
          - {name: SECRETS_ENCRYPTION_KEY, secretRef: encryption-key}
          - {name: EXECUTION_RETENTION, value: 720h}
          - {name: METRICS_ENDPOINT_ENABLED, value: "false"}
          - {name: PUBLIC_URL, value: "$FUSE_URL"}
        volumeMounts:
          - volumeName: files
            mountPath: /data
        probes:
          - type: Startup
            httpGet: {path: /readyz, port: 9090}
            periodSeconds: 5
            failureThreshold: 24
          - type: Readiness
            httpGet: {path: /readyz, port: 9090}
            periodSeconds: 10
          - type: Liveness
            httpGet: {path: /healthz, port: 9090}
            periodSeconds: 30
    scale:
      minReplicas: 1
      maxReplicas: 1
    volumes:
      - name: files
        storageType: AzureFile
        storageName: files
        mountOptions: uid=65532,gid=65532,dir_mode=0750,file_mode=0640
EOF

az containerapp create --resource-group fuse --name fuse --yaml fuse-app.yaml
echo "$FUSE_URL"
```

- `minReplicas: 1` keeps Fuse on when nobody calls it. Without it Azure stops the container, and schedules and
  timers stop with it.
- `mountOptions` gives the share to the user Fuse runs as, 65532, which is not root.

The file has your secrets in plain text. Keep it out of git, and delete it once you saved the encryption key
somewhere safe.

## 6. Check it

Follow [check the deployment](README.md#check-the-deployment). `FUSE_URL` and `ADMIN_KEY` are already set.

## Update

```bash
az containerapp update --resource-group fuse --name fuse \
  --image docker.io/uranustechnologies/fuse:NEW_VERSION
```

Stay with one replica in this setup. More than one on an Azure Files share has not been tested, and this
database size accepts 35 connections, one less than
[two replicas need](README.md#more-than-one-replica). To run several on Azure, use a bigger database and storage
that speaks S3, either from another provider or your own server.

## Problems

| What you see | What to do |
| --- | --- |
| The app does not start | Read the log: `az containerapp logs show --resource-group fuse --name fuse --tail 50` |
| Nothing in that log | The container never ran, for example because the share could not be mounted: add `--type system` to the command above |
| The log says `objectstore/filesystem` and `permission denied` | Check `mountOptions` |
| The log shows a timeout to the database | Check that the server has the rule for Azure services: `az postgres flexible-server firewall-rule list --resource-group fuse --server-name "$DB_SERVER"` |

## Delete everything

Everything is in one resource group. This also deletes the database, its backups and the files.

```bash
az group delete --name fuse --yes
rm fuse-app.yaml
```
