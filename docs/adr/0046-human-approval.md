# 0046. Human approval by secret link

- Status: Accepted
- Date: 2026-12-23
- Deciders: Gustavo Bertoi

## Context and Problem Statement

Real processes need a person to say yes before money moves or a document is sent. Today a workflow can
wait on an awakeable, but someone has to build the message, the page, the check of who answered and
the call that resumes the workflow. How does a workflow ask a person and wait for the answer?

## Decision Drivers

- The person has no account and no API key, only an e-mail address or a phone.
- The link is a credential: it can be guessed, forwarded, logged, or opened by a mail scanner.
- A wait of days must survive restarts and work with several replicas
  ([ADR-0010](0010-durable-execution-journal-and-replay.md), [ADR-0018](0018-high-availability-and-clustering.md)).
- A schema author who forgets about rejection must not end up with a payment nobody approved.

## Considered Options

- **A. An async function with its own table and page.** The node sends the links and ends as async.
  The page stores the answer and delivers it as the async result of the node.
- **B. Awakeables plus a page.** `system/wait` creates the awakeable, another node sends the message.
- **C. Reply in the chat or by e-mail.** Read "yes" from an incoming message.

## Decision Outcome

Chosen option: **A**, `fuse/pkg/approval/request`.

- Each recipient gets their own token of 256 random bits. Only its SHA-256 hash is stored, so a copy of
  the database cannot answer. The answer is tied to the recipient whose link was used.
- `GET /approvals/{token}` only shows the request. The answer is a form `POST`, so a scanner that opens
  links decides nothing. The page has no script, is not cached, and sends no referrer.
- The first answer wins, with one conditional `UPDATE` in the database. The deadline is part of the
  same condition. The workflow also ignores a result for a step it already left.
- By default a rejection or an expiry fails the node, so nothing after it runs. `onReject: continue`
  is the choice of an author who handles both paths.
- The answer travels as a signal, the same way as other async results, so any replica can receive it.
  On restart the workflow reads its approvals: it delivers one decided meanwhile, and sets the deadline
  of a pending one again.
- The async result endpoint refuses a step that has an approval, and the package is not an agent tool.

### Consequences

- Good: one node, no code, for the most common case. It works for people without an account.
- Good: who was asked, who answered and when is in the database, in normalized tables.
- Bad: whoever holds the link can answer. A sign-in would be stronger, but the engine has no users.
- Bad: `PUBLIC_URL` is required and `/approvals/` must be open to the internet.
- Bad: WhatsApp needs an approved template outside the 24 hour window.

## Pros and Cons of the Options

- **B** reuses what exists, but the awakeable id would have to reach the message before the wait starts,
  one id would be shared by everyone asked, and the page would still need the title, the deadline and
  the recipients stored somewhere.
- **C** feels natural in a chat, but free text has to be interpreted, and an e-mail sender is easy to
  forge.

## More Information

- [Approval package](../packages/approval.md)
- Not included: more than one approval for the same request, reminders, and sign-in.
