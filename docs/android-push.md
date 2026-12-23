# Android push notifications (FCM)

The Android app in `mobile/` can receive notifications from the server through
Firebase Cloud Messaging (FCM). This is the operator guide: creating the
Firebase project, configuring the server, enabling notifications in the app and
testing delivery.

The app carries **no** `google-services.json`. The Firebase client options
(project ID, API key, app ID, messaging sender ID) are fetched from the server
at runtime, so one APK works against any instance and no Firebase Gradle plugin
is involved.

## How it fits together

```
Firebase console ──service account JSON──▶ Admin → Settings → Push notifications
                                              │
             GET /api/v1/push/config ◀────────┘  (client Firebase options, public)
                       │
                  Android app ──POST /api/v1/push/devices (authed)──▶ push_devices
                       │
             server event (play logged, sync finished, loan due)
                       │
                       └──▶ internal/push → FCM HTTP v1 → devices
```

- `internal/push` stores configuration and device tokens, mints an OAuth2 token
  from the service account and sends FCM HTTP v1 messages.
- Configuration lives in `instance_settings`; the service-account JSON is sealed
  with the server's `SESSION_SECRET` (the same cipher that protects the BGG
  token).
- Device tokens live in `push_devices` (migration `0012_push.sql`), one row per
  FCM registration token.
- Push joins the Telegram notifier as one channel in `internal/notify`; a
  disabled or unconfigured push channel is a silent no-op, so loan reminders are
  not marked as sent when nothing was delivered.

## 1. Create the Firebase project

1. Open the [Firebase console](https://console.firebase.google.com/) and create
   (or reuse) a project. Its project ID is needed on the server, e.g.
   `the-shelf-prod`.
2. Add an **Android app** to the project with the package name
   `xyz.vandijke.shelf`. This must match `applicationId` in
   `mobile/android/app/build.gradle.kts`; a mismatch makes token registration
   fail with `INVALID_ARGUMENT` or the device never receives messages.
3. Do **not** download `google-services.json`; the app does not use it.
4. Under **Project settings → General**, copy the *Web API key* and the
   *App ID* (`1:…:android:…`), and the *messaging sender ID* from Cloud
   Messaging settings.
5. Under **Project settings → Service accounts**, click *Generate new private
   key* and download the JSON file. This is the credential the Go server uses;
   keep it secret and never commit it.

## 2. Configure the server

Sign in to the web UI as an administrator and open **Settings → Push
notifications**. Fill in:

| Field | Where it comes from |
|---|---|
| Enable push notifications | Leave off until every value below is filled in. |
| Firebase project ID | Firebase **Project settings → General**. |
| Messaging sender ID | Firebase **Cloud Messaging** tab. |
| Web API key | Firebase **Project settings → General** (`AIza…`). |
| Android app ID | Firebase **Project settings → General** (`1:…:android:…`). |
| Service account JSON | The private-key file downloaded in step 1.5. |

The service account is write-only in the UI: once stored it is shown as
"configured" and blanking the textarea keeps the saved value. Use *Clear the
stored service account* to remove it. Saving an invalid key or incomplete
client configuration is rejected before anything is stored.

The saved settings map to these `instance_settings` keys, if you prefer to
inspect them: `push.enabled`, `push.project_id`, `push.api_key`,
`push.app_id`, `push.messaging_sender_id`, `push.service_account`.

## 3. Enable notifications in the app

1. Install and sign in to the Android app.
2. On first sign-in the app turns notifications on by itself: Android 13+ shows
   the notification permission prompt, then the app requests an FCM token,
   registers it with the server and remembers the choice. Later launches
   restore Firebase without asking again.
3. If the permission prompt is denied, the app remembers that choice and does
   not prompt again. Re-enable notifications in the system app settings, then
   switch **Settings → Notifications → Alerts on this phone** on.
4. Turning the switch off is an explicit opt-out: the app unregisters the token
   from the server and deletes it from Firebase, and later sign-ins leave
   notifications off. The device is re-checked on every launch and when Android
   rotates the token.

## 4. Test delivery

In **Settings → Push notifications**, click **Send test notification**. The
server delivers to every registered device and reports the count:

- *Test notification sent to N devices* — delivery accepted by FCM.
- *No devices are registered yet* — open the app once with push enabled.
- *… N failed* — check the server log; tokens FCM reports as gone are disabled
  automatically and stop counting as active.

## 5. What triggers a notification

Push uses the same events as the existing Telegram notifier:

| Event | Source |
|---|---|
| A play is logged | `internal/plays` |
| A BoardGameGeek sync finishes | `internal/collection` |
| A loan is due for a reminder | `internal/loans` |

## Troubleshooting

- **No "Notifications" section in the app** — the server is not returning a
  complete configuration. Check that push is enabled and all four client fields
  are saved; `curl https://your-host/api/v1/push/config` shows what the app
  sees.
- **`INVALID_ARGUMENT` / `UNREGISTERED` in the log** — the Android package name
  does not match the Firebase Android app, or the token belongs to a deleted
  install. The token is disabled automatically; re-enable the switch in the app.
- **`FCM access token rejected`** — the service-account JSON is wrong or was
  revoked. Generate a new key and paste it into the settings.
- **Nothing arrives while the app is open** — foreground messages are shown as
  an in-app banner, not by the system tray.
- **Server has no `SESSION_SECRET`** — the service account cannot be encrypted,
  so saving it fails. Set `SESSION_SECRET` before configuring push.

## Security notes

- The client Firebase values are public by design; they are embedded in every
  app build. The service account is never sent to clients.
- `/api/v1/push/config` is unauthenticated so a fresh install can read the
  Firebase options before it holds a token.
- Device registration requires a `write`-scoped token; a device can only remove
  its own token.
