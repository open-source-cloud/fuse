# Five team processes

Complete workflows, one for each team. Each one uses made-up data and connects several packages, so
you can read it as a starting point for your own.

| Workflow | Starts with | What it does |
| --- | --- | --- |
| [`release-with-approval`](release-with-approval.json) | Webhook | Engineering. Asks a person by e-mail, runs the deploy command over SSH, and tells the team on Telegram if it worked, failed or was not approved |
| [`weekly-sales-report`](weekly-sales-report.json) | Mondays at 7:00 | Data. Reads the orders of the last 7 days, adds them up per customer, and sends a spreadsheet by e-mail |
| [`customer-feedback`](customer-feedback.json) | Webhook | Product. A model labels each message, the message is saved, and urgent ones go to Telegram |
| [`invoice-to-payment`](invoice-to-payment.json) | E-mail | Finance. Reads the XML of a Brazilian invoice (NF-e), looks for the purchase order, asks a person, and saves the payment |
| [`contracts-to-spreadsheet`](contracts-to-spreadsheet.json) | API call | Operations. Reads PDF contracts, uses OCR on scanned ones, and lists the other party, the value and the end date in a spreadsheet |

`fuse seed examples` does not load this folder, because some of these workflows start by themselves.

## What you need

| | release | sales | feedback | invoice | contracts |
| --- | --- | --- | --- | --- | --- |
| PostgreSQL with [`setup.sql`](setup.sql) | | yes | yes | yes | |
| An SMTP server on `localhost:1025`, such as [Mailpit](https://mailpit.axllent.org) | yes | yes | | yes | |
| A Telegram bot | yes | | yes | | |
| A model provider ([variables](../../.env.example)) | | | yes | | yes |
| A server with SSH | yes | | | | |
| Tesseract (it is in the container image) | | | | | yes |

The engine refuses a workflow that connects to its own PostgreSQL server. So use another server for
these tables, or run the engine with `DB_DRIVER=memory`, which keeps nothing after it stops:

```bash
createdb shop && psql shop -f examples/teams/setup.sql
mkdir -p data/fuse/files && cp -r examples/teams/files/contracts data/fuse/files/

export DB_DRIVER=memory
export OBJECT_STORE_DRIVER=filesystem
export PUBLIC_URL=http://localhost:9090
export EMAIL_SMTP_ADDR=127.0.0.1:2525
export SSH_EXEC_ALLOWED_HOSTS=app.example.com
make run
```

## Load them

Save the credentials the workflows name. With the default `SECRETS_DRIVER=memory` they are lost when
the engine stops, so save them again after a restart.

```bash
credential() {
  curl -X PUT "http://localhost:9090/v1/credentials/$1" -H 'Content-Type: application/json' -d "$2"
}

credential shop-db '{"type":"postgres","fields":{"dsn":"postgres://user:password@localhost:5432/shop"}}'
credential team-bot '{"type":"telegram","fields":{"token":"<bot token>"}}'
credential release-hook '{"type":"webhook","fields":{"secret":"<a long random text>"}}'
credential feedback-hook '{"type":"webhook","fields":{"secret":"<a long random text>"}}'
credential app-server "$(jq -n --rawfile key ~/.ssh/deploy_key '{type: "ssh", fields: {privateKey: $key}}')"
```

Before you save a workflow, change in its file what is only an example: the e-mail addresses, the
Telegram `chatId` and, in `release-with-approval`, the `host`, `hostKey` and `command`.

```bash
curl -X PUT http://localhost:9090/v1/schemas/customer-feedback \
  -H 'Content-Type: application/json' -d @examples/teams/customer-feedback.json
```

A new schedule or e-mail address starts to work within 30 seconds.

## Run them

The two webhooks check the signature of the body:

```bash
hook() {
  signature=$(printf '%s' "$3" | openssl dgst -sha256 -hmac "$2" -r | cut -d' ' -f1)
  curl "http://localhost:9090/v1/hooks/$1" -H 'Content-Type: application/json' \
    -H "X-Hub-Signature-256: sha256=$signature" -d "$3"
}

hook release '<secret>' '{"version": "1.4.0", "notes": "Fixes the login page."}'
hook feedback '<secret>' '{"feedback": {"customer": "Ana", "message": "Nobody can log in since 9 am."}}'
```

Send the invoice to the engine as an e-mail with an attachment:

```bash
curl smtp://localhost:2525 --mail-from billing@supplier.example --mail-rcpt invoices@in.example.com \
  -H 'From: billing@supplier.example' -H 'To: invoices@in.example.com' -H 'Subject: Invoice 1234' \
  -H 'Message-ID: <invoice-1234@supplier.example>' -F '=Invoice attached.' \
  -F '=@examples/teams/files/invoice.xml;type=application/xml;encoder=base64'
```

Start the report and the contracts by hand:

```bash
curl http://localhost:9090/v1/workflows/trigger -H 'Content-Type: application/json' \
  -d '{"schemaID": "weekly-sales-report"}'
curl http://localhost:9090/v1/workflows/trigger -H 'Content-Type: application/json' \
  -d '{"schemaID": "contracts-to-spreadsheet",
       "input": {"files": ["contracts/cleaning.pdf", "contracts/delivery-scanned.pdf"]}}'
```

The answer has a `workflowId`. `GET /v1/workflows/{workflowId}/trace` shows every step with its input
and output. The spreadsheets are in `data/fuse/files/reports/`.

## Before real use

- The invoice workflow does not check the digital signature of the NF-e or the sender of the e-mail.
  Do both before you pay someone. It saves a payment in a table and moves no money.
- An invoice only goes on when exactly one open purchase order has the same supplier and total.
- An e-mail without an XML file fails the invoice workflow at `attachment`.
- A model can read a contract wrong. Have a person check the spreadsheet against the files.
