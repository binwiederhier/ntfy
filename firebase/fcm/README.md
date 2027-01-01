# `firebase/fcm/` -- vendored messaging client of the Firebase Admin SDK

The directories `messaging/`, `internal/` and `errorutils/` are a **verbatim copy of the files of the
[Firebase Admin SDK for Go](https://github.com/firebase/firebase-admin-go) that send FCM messages**, plus
one small patch that makes them work without the rest of the SDK.

- **Source:** `firebase.google.com/go/v4`, files listed in `FCM_SDK_FILES` in the [Makefile](../Makefile)
- **Version:** recorded in `GENERATED_FROM` (also sent to FCM in the `X-Firebase-Client` header, like the SDK does)
- **Local modifications:** `patches/` (see [The patch](#the-patch))
- **Update mechanism:** Manual -- `make update-fcm FCM_SDK_VERSION=v4.x.y`, then commit (see [Updating](#updating))

## Why this exists

ntfy only sends messages to FCM: one `POST .../messages:send` per message. As a dependency, the SDK
brought along Firestore, Cloud Storage, gRPC, OpenTelemetry and more: about 450 packages and half the
size of the server binary ([#2298](https://github.com/binwiederhier/ntfy/issues/2298)). The files that
build, send and retry a message, and that read FCM's errors, only need the standard library, once the
one call that creates the HTTP client is replaced. So we copy those files, and create the HTTP client
ourselves.

## What's here

| File | Origin |
|------|--------|
| `messaging/messaging.go`, `messaging/messaging_utils.go` | SDK: the message types and their JSON, validation, `Send`, `SendDryRun`, `IsUnregistered` and the like |
| `internal/http_client.go`, `internal/errors.go`, `internal/internal.go` | SDK: requests with retries, error parsing, config types |
| `errorutils/errorutils.go` | SDK: `HTTPResponse(err)`, for the status, headers and body of a failed send |
| `patches/0001-standalone-messaging-client.patch` | ours (see below) |
| `GENERATED_FROM` | the SDK version the copy was made from |
| `client.go`, `client_test.go` | ours: `NewClient(keyFile)`, which reads the service account key and creates the HTTP client |
| `fcmtest/` | ours: a fake of FCM and of the token endpoint, for tests |

The access token comes from [golang.org/x/oauth2](https://pkg.go.dev/golang.org/x/oauth2) (`jwt` package,
a normal dependency, maintained by the Go team): it signs a JWT with the service account key, exchanges
it for an access token, and gets a new one when that expires.

## The patch

`patches/0001-standalone-messaging-client.patch` removes what needs `google.golang.org/api`:

- `messaging.NewClient` takes the HTTP client and the endpoint as arguments, instead of creating the
  client with `transport.NewHTTPClient`; `Client` loses its topic management part (`iidClient`)
- `internal.NewHTTPClient` is removed, as are the `Opts []option.ClientOption` fields of the config types

One *mechanical* transform is applied with `sed`, not the patch: the import of the SDK's `internal`
package becomes `heckel.io/ntfy/v2/firebase/fcm/internal`.

## Updating

```
make update-fcm FCM_SDK_VERSION=v4.x.y   # downloads that version, copies the files, applies patches/*.patch
```

If the patch no longer applies, refresh it as part of the update. Then run the tests: the request
bodies are pinned byte for byte in `server/testdata/firebase_requests.golden.json` and
`firebase/testdata/device_requests.golden.json`, so a change in what is sent to FCM shows up there.

`make fcm-check` (wired into `make check`) derives the copy again from the SDK and the patches, and
fails if it differs from what is committed, which catches hand-edits. It downloads the SDK into the Go
module cache; the SDK is not in `go.mod`.

## License

These files are copyright Google, under the Apache License 2.0 (headers preserved in each file; the
patch is the list of changes). ntfy's own [LICENSE](../LICENSE) is the same license.

`make fcm-version-check` (part of `make update` and `make check`) prints a note when the SDK has a
newer release than the one in `GENERATED_FROM`, and never fails. Dependabot cannot see a copy, so this
note is how we learn about new versions; updating stays a manual step with a review of the diff.
