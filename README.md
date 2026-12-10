# Togavsu Today's Docket

Today's Docket puts one widget on the Togavsu home screen. It lists your calendar items for today: the time, the title, the matter, and the place. Today runs from midnight to midnight in the firm's time zone.

It's the smallest Togavsu module there is. It stores nothing, makes no internet connections, and uses no AI. That makes it a good first module to install when you want to see how installing a module works.

## What you see

- Only items you're on. An item someone else is on stays off your list.
- Only items on matters you can open. A matter walled off from you keeps its items off your list.
- All-day items first, then the rest by start time.
- Click an item to open it on the calendar. Click the widget's title to open the whole calendar.

Admins, attorneys, and staff can add the widget to Home. Accountant and client sign-ins can't add it, and opening it by hand shows them nothing. That matches the core: those roles can't read the calendar.

## Installing the module

An admin installs **Today's Docket** from **Administrative > Modules and marketplace**. A firm without marketplace access downloads `todays-docket.signed.json` from this repository's release page and uploads it under **Install from a file**. All three permissions are required:

| Permission | Why |
| --- | --- |
| `calendar:read` | List your calendar items for today |
| `matters:read` | Show the matter number and name beside each item |
| `firm:read` | Read the firm's time zone, so today starts and ends at the firm's midnight |

Then open Home, choose **Edit layout**, pick **Today's docket** under **Add widget**, and press **Add**.

If the firm has no time zone set, the widget uses UTC and says so.

## For agents and scripts

`GET /m/todays-docket/api/today` returns the same day as JSON. Send the viewer's context token in the `X-Togavsu-Context-Token` header. The answer holds `date`, `time_zone`, and `items`; each item has `id`, `title`, `kind`, `starts_at`, `ends_at`, `all_day`, `time`, `matter_id`, `matter`, and `location`. A role that can't read the calendar gets 403.

`GET /m/todays-docket/api/openapi.json` describes this endpoint (operation `getTodaysDocket`). Togavsu turns each operation in it into a tool a firm's agents can call.

## Build and test

You need Go 1.27 and, for the full test run, a Postgres 17 superuser URL in `TOGAVSU_TEST_DATABASE_URL`. The acceptance test runs the real core in the test process through the module kit (`pkg/modulekit/coretest`). Without the URL it skips.

```sh
go test ./...
go run github.com/CharitonMedia/togavsu/cmd/togavsu-module check package
docker build -t togavsu-todays-docket .
```

To sign a test package with a throwaway key:

```sh
openssl rand -base64 32 > signing.key
go run ./cmd/todays-docket package -key signing.key -out todays-docket.signed.json
```

The command prints the public key to add under **Trusted signing keys**. Keep real release keys out of this repository.

Today's Docket is free for a firm's own practice. Hosting it for other firms takes a paid license; see [LICENSE](LICENSE).
