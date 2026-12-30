# Add fixed values the agent never sees

A preset is a value you set on a [Connection](connections.md), such as an email
signature, a reply address or a legal footer. AwaitOK adds it to every new
proposal for that account. The executor receives it as an ordinary payload field.

- **Agents** cannot see or set the field. It is missing from the tool schema and
  a proposal that names it fails like any unknown field.
- **Reviewers** see one collapsed line naming the added fields. Opening it shows
  the values and a preview of any HTML.
- **Approval** covers the exact value. It is part of the stored revision, its
  hash and the signed webhook.

## Add an email signature

The [signature example](../examples/config/signature.json) is a complete deployment.

1. Declare the field in the [contract](../examples/config/email.signature.json).
   `x-awaitok-media-type` marks it as HTML. Leave it out for plain values.

   ```json
   {"signature": {"type": "string", "x-awaitok-media-type": "text/html"}}
   ```

2. Set the value on the Connection by action type and field.

   ```json
   {"presets": {"email.send": {"/signature": {"file": "signatures/office.html"}}}}
   ```

   Each Connection has its own values, so a sales account can carry a different
   signature from the office account for the same action.

   Use a string, number or boolean directly, or `{"file": "…"}` for text in a
   file. Paths are relative to the deployment file and cannot leave its directory.

3. Update the executor's [SDK](executor-sdks.md) and give it the same contract
   file. Older versions reject the HTML annotation.
4. Update the contract's `sha256`, run `awaitok validate` and restart.

The field description of every other input remains visible to agents. Tell them
there to leave out a closing, without mentioning the signature itself.

## Rules for presets

- The field must be a top-level string, number, integer or boolean with a direct
  `type`. It cannot appear in `edit_paths` or be `x-awaitok-bindable`.
- A preset on one Connection hides the field on every Connection of that action
  type. If the field is required, each of them needs a preset.
- One value can hold up to 128 KiB. The whole webhook is limited to 1 MiB.
- [Approval rules](rules.md) see the filled payload. To simulate them, choose the
  account with `awaitok evaluate --connection office` or `"connection": "office"`
  in a [rule test](operator-cli.md#test-a-rule-set).

A changed value applies to new proposals after a restart. Open proposals keep the
value they were submitted with. Adding or removing a preset field changes the
approved configuration, so it blocks open proposals and suspends pending
deliveries for that account.

Do not put secrets in presets. Reviewers can read them and AwaitOK stores them
with each revision.

## HTML and images

Only a preset can fill an HTML field, so an agent cannot supply markup for it.
`awaitok validate` and startup reject anything outside a small static subset.

| Allowed | Rejected |
| --- | --- |
| Text formatting, lists, tables, `div` and `span` | Scripts, styles, forms, frames, comments and unclosed tags |
| Inline `style` without resources | `url()`, `@` rules, backslashes, event handlers, `id` and `class` |
| `http`, `https`, `mailto` and `tel` links | Relative, `javascript:` and `data:` links |
| PNG, JPEG and GIF images embedded as `data:` | Image files, remote images, `cid:` and SVG |

AwaitOK never rewrites the file. Close every tag except `br`, `hr` and `img`.
To embed a logo, encode it and paste the result after `data:image/png;base64,`.

```sh
base64 < logo.png | tr -d '\n'
```

```html
<p>Kind regards<br><b>Alex Example</b></p>
<img src="data:image/png;base64,iVBORw0KGgo…" width="120" alt="Example Ltd">
```

The review page shows the HTML in a sandboxed frame that blocks scripts, forms
and network requests.

## Send the email from an executor

The signed `preset_fields` list names the fields AwaitOK added, for example
`["/signature"]`. All other text comes from the agent. **Escape it before placing
it in HTML.** Some email clients do not display `data:` images, so send them as
inline attachments.

```python
import base64
import html
import re
from email.message import EmailMessage
from email.utils import make_msgid

IMAGE = re.compile(r'src="data:image/(png|jpeg|gif);base64,([A-Za-z0-9+/=]+)"')


def build_email(sender, payload):
    images = []

    def attach(match):
        cid = make_msgid(domain="awaitok.invalid")
        images.append((match[1], base64.b64decode(match[2]), cid))
        return f'src="cid:{cid[1:-1]}"'

    # Convert images in the preset only, before adding any proposed text.
    signature = IMAGE.sub(attach, payload["signature"])
    body = html.escape(payload["body"]).replace("\n", "<br>\n")

    message = EmailMessage()
    message["From"], message["To"], message["Subject"] = sender, payload["to"], payload["subject"]
    message.set_content(payload["body"])
    message.add_alternative(f"<div>{body}</div>\n{signature}", subtype="html")
    for subtype, data, cid in images:
        message.get_payload()[1].add_related(data, "image", subtype, cid=cid, disposition="inline")
    return message
```

The pattern expects double quotes around `src`. In Go use `html.EscapeString` for
the body and the same pattern with `regexp`. With Nodemailer, escape the body and
set `attachDataUrls: true` to convert the images.

The text alternative above has no signature. Add a second plain-text field with
its own preset if you need one there.
