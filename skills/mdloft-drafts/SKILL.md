---
name: mdloft-drafts
description: Use when you write a message for the user to send (Slack, email, PR or MR comment, description). Saves the draft in mdloft so the user can read and edit it in the browser, keeps your revisions in sync with their edits, and copies the text to the clipboard.
---

# mdloft drafts

Save every message you draft for the user in mdloft. The user reads and edits it in the mdloft Drafting view. You revise the same draft, so their edits are never lost.

Needs a running mdloft server started with `-drafting <folder>`. The commands below use the default address `http://127.0.0.1:7645`. If the server runs elsewhere, add `--url <origin>` to every command.

## Create

Use one UTF-8 scratch file for each message. Write the message once to that file. Then save it, and copy it only if the save succeeds:

```bash
mdloft draft create --title "<short title>" --destination "<where it goes>" --file "<draft-file>" > "<draft-file>.receipt.json" &&
pbcopy < "<draft-file>" && cat "<draft-file>"
```

The receipt holds the draft ID, hash and link. Show the link to the user outside the message. Keep titles, destinations, receipts and links out of the message file and the clipboard. Do not also retype the message in chat.

The CLI keeps revision state in a private `<draft-file>.hash` file next to the draft file.

Use a new file for each different message. Reuse the same file and draft ID when you revise a message. Use `mdloft draft list` to find an ID.

## Revise

1. Pull the user's latest saved text into the file:

```bash
mdloft draft sync "<id>" --file "<draft-file>"
```

The output is a short diff, or "unchanged". Edit the file with your normal edit tool. Keep the user's edits that are not part of the change.

2. Save, then copy only if the save succeeds:

```bash
mdloft draft update "<id>" --file "<draft-file>" &&
pbcopy < "<draft-file>"
```

The CLI prints the accepted diff. Do not print the whole draft again after each update.

## Conflicts

If sync or update reports a conflict, keep your candidate text. Sync the same draft ID into a new scratch file, apply the change to that saved text, and update from the new file. Retry once. If it conflicts again, stop and tell the user.

If a save fails, report the error. Do not write the draft files directly, and do not copy text that was not saved.

## Sending

Never send the draft yourself. The user sends it from their own client.

Exception: when the user approves a GitLab merge request comment for posting, post it in one step (needs `glab`, logged in):

```bash
mdloft draft post "<id>" --gitlab "<merge request URL>"
```

It posts the latest saved text as one general note, records `Posted: <note URL>` as the draft destination, and refuses to post the same draft twice (`--force` posts again).

On Linux, replace `pbcopy` with `xclip -selection clipboard` or `wl-copy`.
