# Satang

Satang is a Go-based backend workspace for personal finance data built on DynamoDB.

The repository is split into:
- `app/`: Go module organized by domain package (e.g. `transaction`, `wallet`, `category`), plus shared clients, repository base, utilities, and Lambda handlers.
- `infrastructure/`: Terraform configuration to provision DynamoDB resources in AWS.

## Repository Structure

```text
.
├── app/
│   ├── <domain>/        # One package per domain (transaction, wallet, category, ...)
│   ├── auth/
│   ├── clients/
│   ├── repository/
│   ├── lambda/
│   ├── utils/
│   └── go.mod
├── scripts/
├── docker-compose.local.yml
├── template.sam.yaml
├── infrastructure/
│   └── terraform/
└── README.md
```

## Prerequisites

- Go `1.25.7+`
- Docker (for local DynamoDB)
- AWS CLI v2 (for local DynamoDB table initialization)
- AWS SAM CLI (for local API Gateway + Lambda emulation)
- AWS credentials/profile configured (for real AWS access)
- Terraform `1.5+` (for infrastructure deployment)

## Quick Start

1. Prepare local dependencies for SAM (DynamoDB Local + table init + SAM build):

```bash
make local-up
```

2. Start local API Gateway + Lambda (keep this running in another terminal):

```bash
make sam-local-api
```

3. Run Go tests:

```bash
cd app
go test ./...
```

4. (Optional) Provision DynamoDB in AWS with Terraform:

```bash
cd infrastructure/terraform
terraform init
terraform plan
terraform apply
```

## Environment Variables (App)

The DynamoDB client supports local mode with these variables:

- `ENVIRONMENT=local`
- `AWS_DYNAMODB_ENDPOINT=http://localhost:8000` (optional, defaults to localhost in local mode)

Without local mode, the app uses AWS SDK default credential/provider chain.

## Authentication

AWS deployments outside `local` provision a Cognito user pool and app client, and
API Gateway requires a valid Cognito JWT on every deployed route. Send the
Cognito **ID token** in the `Authorization: Bearer <token>` header; API Gateway
validates it before invoking a Lambda. The Lambda uses its verified `sub` claim
as the data owner ID and syncs the user's `name` and `email` claims to the
DynamoDB user profile.

Local SAM intentionally skips Cognito authentication. It uses the configured
`LOCAL_USER_ID` (`local-user`) for local data only. This local bypass is not
present in AWS deployments; use staging to exercise Cognito authorization.

See [infrastructure/README.md](./infrastructure/README.md) for staging Cognito
outputs and commands to sign up, obtain an ID token, and call the API.

## Additional Documentation

- App usage and internals: `app/README.md`
- Terraform and deployment details: `infrastructure/README.md`

## Local Development with SAM (API Gateway -> Lambda -> DynamoDB Local)

This flow gives you a local HTTP endpoint that emulates API Gateway and triggers your Lambda handlers, while persisting data in DynamoDB Local.

### Local development start commands

Use two terminals from repository root:

Terminal 1:

```bash
make local-up
```

Terminal 2:

```bash
make sam-local-api
```

After startup, use:

```text
http://127.0.0.1:3000
```

### 1. Start local dependencies

From repository root:

```bash
make local-up
```

What this does:
- Starts DynamoDB Local (`localhost:8000`) via Docker
- Persists DynamoDB data in Docker volume `satang_dynamodb-data`
- Creates `satang-dynamodb` table (with `GSI1`, `GSI2`, `GSI3`) if missing
- Builds SAM artifacts into `.aws-sam/build/`

To reset local DynamoDB data, remove the volume:

```bash
docker volume rm satang_dynamodb-data
```

### 2. Run local API Gateway + Lambda

In a separate terminal:

```bash
make sam-local-api
```

API base URL:

```text
http://127.0.0.1:3000
```

### 3. Send HTTP requests

Routes are defined in `template.sam.yaml` under the `/api/v1.0` prefix. Example:

```bash
curl -i "http://127.0.0.1:3000/api/v1.0/<resource>"
```

For a first sync, send an empty version 1 batch:

```bash
curl -i -X POST "http://127.0.0.1:3000/api/v1.0/sync" \
  -H "Content-Type: application/json" \
  -d '{"version":1,"operations":[]}'
```

Local SAM uses `local-user` without authentication; AWS deployments require a
Cognito ID token. See the [sync contract](./app/sync/README.md) for the full
protocol and fresh-dataset rollout prerequisite.

See `app/README.md` for how handlers map to domains.

### 4. Verify records directly in DynamoDB Local (optional)

```bash
AWS_ACCESS_KEY_ID=local AWS_SECRET_ACCESS_KEY=local AWS_DEFAULT_REGION=ap-southeast-1 \
aws dynamodb scan --table-name satang-dynamodb --endpoint-url http://localhost:8000
```

### 5. Stop local services

```bash
make local-dynamodb-down
```

To stop SAM local API, press `Ctrl+C` in the terminal running `make sam-local-api`.
