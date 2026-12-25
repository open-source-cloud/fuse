# Telegram

Package id: `fuse/pkg/telegram`

Sends and manages messages through the official [Telegram Bot API](https://core.telegram.org/bots/api).
Updates (messages, button presses) start workflows through the webhook trigger.

## Connect a bot

1. Create the bot with [@BotFather](https://t.me/BotFather) and copy its token.
2. Save it once as a credential, for example `support-bot` with fields `token` and
   `webhookSecret` (any long random string).
3. Create the workflow that receives updates, with a webhook trigger that checks Telegram's
   secret header and names the bot:

   ```json
   "triggerConfig": {
     "type": "webhook",
     "webhook": {
       "path": "/telegram/support",
       "secret": "{{credential:support-bot.webhookSecret}}",
       "verify": { "type": "token" },
       "telegram": {
         "token": "{{credential:support-bot.token}}",
         "allowedUpdates": ["message", "callback_query"]
       }
     }
   }
   ```

4. Set `PUBLIC_URL` on the engine to the URL Telegram can reach (base path included, for example
   `https://api.example.com/fuse`). When the schema is saved, or a version is activated, the
   engine calls `setWebhook` with `PUBLIC_URL/v1/hooks/telegram/support` and the trigger's secret
   as `secret_token`. Telegram then posts every update to that route, and the trigger rejects
   anything without the right `X-Telegram-Bot-Api-Secret-Token`.

The save response has a `telegramWebhook` field: `{"action": "set", "url": "..."}`, or
`{"action": "failed", "error": "..."}` when `PUBLIC_URL` is missing, a credential does not
resolve or Telegram refuses (the schema is saved either way; save it again once fixed). Saving a
version without the `telegram` block calls `deleteWebhook`, and moving the trigger to another bot
deletes the old bot's webhook.

The secret must be 1 to 256 characters of `A-Z`, `a-z`, `0-9`, `_` and `-` (a Bot API rule).

Without the `telegram` block, run `set-webhook` once yourself (for example from a small setup
workflow) with `url = https://<engine>/v1/hooks/telegram/support` and `secretToken` mapped from
the same credential field. If `secretToken` is empty, `set-webhook` generates one and returns it;
save it as the trigger's secret.

The update is the trigger input: `trigger.message.chat.id`, `trigger.message.text`,
`trigger.callback_query.data`, and so on.

### Local development

Without a public URL, call `delete-webhook` once, then poll with `get-updates` from a cron
workflow. Pass the returned `nextOffset` as `offset` on the next call to confirm the updates you
handled. `wait` turns on long polling (up to 50 seconds).

## Functions

Every function takes `token` (map it from a credential) and `timeout` in seconds.

| Function | Bot API method | Main inputs |
| --- | --- | --- |
| `send-message` | sendMessage | `chatId`, `text`, `parseMode` (MarkdownV2, HTML), `replyMarkup`, `replyToMessageId`, `disableNotification`, `disableLinkPreview` |
| `send-photo` | sendPhoto | `chatId`, `photo` (URL or file_id) or `file` (object store key), `caption`, `parseMode`, `replyMarkup` |
| `send-document` | sendDocument | `chatId`, `document` or `file`, `caption`, `parseMode`, `replyMarkup` |
| `edit-message-text` | editMessageText | `chatId`, `messageId`, `text`, `parseMode`, `replyMarkup` |
| `delete-message` | deleteMessage | `chatId`, `messageId` |
| `answer-callback-query` | answerCallbackQuery | `callbackQueryId`, `text`, `showAlert` |
| `set-webhook` | setWebhook | `url`, `secretToken`, `allowedUpdates`, `dropPendingUpdates` |
| `delete-webhook` | deleteWebhook | `dropPendingUpdates` |
| `get-updates` | getUpdates | `offset`, `limit`, `wait`, `allowedUpdates` |
| `download-file` | getFile + download | `fileId`, `file` (key to save to) |
| `get-me` | getMe | none |

Send functions return `messageId` and the Bot API `result`.

Inline keyboard example for `replyMarkup`:

```json
{ "inline_keyboard": [[ { "text": "Confirm", "callback_data": "confirm:123" } ]] }
```

A press arrives as an update with `callback_query`; answer it with `answer-callback-query`.

## Files

`send-photo` and `send-document` upload from the object store when `file` is set (keys are
relative to `files/`, see the sheet package docs). `download-file` saves a file sent to the bot
(up to 20 MB, the Bot API limit) under `telegram/<file_unique_id>/<name>` unless `file` is set.

## Errors and rate limits

A Bot API error fails the node with `error` and `errorCode`. When Telegram rate limits the bot
(429), the output also has `retryAfter` in seconds, so a retry policy (ADR-0022) or a rate limit
on the node (ADR-0016) can space the calls. The token is part of the Bot API URL, so errors are
built without the URL and never contain it.

## AI agents

No telegram function is offered to `ai/agent` as a tool: every one takes the bot token as input,
which the model would have to produce and the LLM provider would see. Send the agent's answer
with a `send-message` node after the agent node.
