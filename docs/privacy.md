# Privacy policy

**Last updated:** December 23, 2026

This privacy policy describes how ntfy LLC ("ntfy", "we", "us", or "our") collects, uses, and handles your information
when you use the ntfy.sh service, web app, and mobile applications (Android and iOS).

## Our commitment to privacy

We love free software, and we're doing this because it's fun. We have no bad intentions, and **we will
never monetize or sell your information**. We share it only in the few cases described in
[When we share your information](#when-we-share-your-information). The ntfy service and software will always
stay free and open source.
If you don't trust us or your messages are sensitive, you can [self-host your own ntfy server](install.md).

## Information we collect

### Account information (optional)

If you create an account on ntfy.sh, we collect:

- **Username** - A unique identifier you choose
- **Password** - Stored as a secure bcrypt hash (we never store your plaintext password)
- **Email address** - If you add an email address to your account for account recovery and password resets, for use
  with the email notification feature, or if you subscribe to a paid plan (for billing purposes via Stripe). Email
  addresses you add to your account are verified by sending a confirmation link.
- **Phone number** - Only if you enable the phone call notification feature (verified via SMS/call)

You can use ntfy without creating an account. Anonymous usage is fully supported.

### Messages and notifications

- **Message content** - Messages you publish are temporarily cached on our servers (default: 12 hours) to support 
  message polling and to overcome client network disruptions. Messages are deleted after the cache duration expires.
  Cached messages may also be contained in our database backups, which are deleted after 14 days (see
  [Logs and backups](#logs-and-backups)).
- **Attachments** - File attachments are temporarily stored (default: 3 hours) and then automatically deleted.
- **Topic names** - The topic names you publish to or subscribe to are processed by our servers.

### Technical information

- **IP addresses and server logs** - Used for rate limiting and to detect and investigate abuse. Our servers log
  each request, including your IP address, the time, the requested URL (which includes the topic name and any
  query parameters), the response status, and your client's user agent. Our server logs also record events such
  as published messages (sender IP address, topic, username if logged in, message ID and size, but not the
  message text) and the recipient address of email notifications. See [Logs and backups](#logs-and-backups).
- **Access tokens** - If you create access tokens, we store the token value, an optional label, last access time, 
  and the IP address of the last access.
- **Web push subscriptions** - If you enable browser notifications, we store your browser's push subscription 
  endpoint to deliver notifications.
- **Mobile device registrations** - The Android (Google Play) and iOS apps register with our servers to receive
  notifications. We store the device's Firebase installation ID and push token, the platform (Android or iOS),
  the app version, the topics the app subscribes to, your username if the app is logged in, and the IP address of
  the last registration (for IPv6, only the network prefix). See [Firebase Cloud Messaging](#firebase-cloud-messaging-fcm).

### Billing information (paid plans only)

If you subscribe to a paid plan, payment processing is handled by Stripe. We store:

- Stripe customer ID
- Subscription status and billing period

We do not store your credit card numbers or payment details directly. These are handled entirely by Stripe.

## Third-party services

To provide the ntfy.sh service, we use the following third-party services:

### Firebase Cloud Messaging (FCM)

We use Google's Firebase Cloud Messaging to deliver push notifications to Android and iOS devices. When you 
receive a notification through the mobile apps (Google Play or App Store versions):

- Message metadata and content may be transmitted through Google's FCM infrastructure
- If your app is registered for per-device delivery (see [Technical information](#technical-information)),
  notifications are sent to your device directly. In that case, the full message content (including title and
  body) is transmitted through FCM, and for iOS through Apple's Push Notification service, also for topics that
  require you to log in. Before sending, we check that your account (or, for apps without a login, anyone) may
  read the topic.
- Google's [privacy policy](https://policies.google.com/privacy) applies to their handling of this data

**To avoid FCM entirely:** Download the [F-Droid version](https://f-droid.org/en/packages/io.heckel.ntfy/) of 
the Android app and use a self-hosted server, or use the instant delivery feature with your own server.

### Twilio (phone calls)

If you use the phone call notification feature (`X-Call` header), we use Twilio to:

- Make voice calls to your verified phone number
- Send SMS or voice calls for phone number verification

Your phone number is shared with Twilio to deliver these services. Twilio's 
[privacy policy](https://www.twilio.com/legal/privacy) applies.

### Amazon SES (email delivery)

If you use the email notification feature (`X-Email` header), or when ntfy sends account-related emails (email 
address verification and password reset links), we use Amazon Simple Email Service (SES) to deliver emails. The 
recipient email address and message content are transmitted through Amazon's infrastructure. Amazon's 
[privacy policy](https://aws.amazon.com/privacy/) applies.

### Stripe (payments)

If you subscribe to a paid plan, payments are processed by Stripe. Your payment information is handled directly 
by Stripe and is subject to Stripe's [privacy policy](https://stripe.com/privacy).

Note: We have explicitly disabled Stripe's telemetry features in our integration.

### Web push providers

If you enable browser notifications in the ntfy web app, push messages are delivered through your browser 
vendor's push service:

- Google (Chrome)
- Mozilla (Firefox)
- Apple (Safari)
- Microsoft (Edge)

Your browser's push subscription endpoint is shared with these providers to deliver notifications.

## Mobile applications

### Android app

The Android app is available from two sources:

- **Google Play Store** - Uses Firebase Cloud Messaging for push notifications. Firebase Analytics is 
  **explicitly disabled** in our app.
- **F-Droid** - Does not include any Google services or Firebase. Uses a foreground service to maintain 
  a direct connection to the server.

The Android app stores the following data locally on your device:

- Subscribed topics and their settings
- Cached notifications
- User credentials (if you add a server with authentication)
- Application logs (for debugging, stored locally only)

### iOS app

The iOS app uses Firebase Cloud Messaging (via Apple Push Notification service) to deliver notifications. 
The app stores the following data locally on your device:

- Subscribed topics
- Cached notifications
- User credentials (if configured)

## Web application

The ntfy web app is a static website that stores all data locally in your browser:

- **IndexedDB** - Stores your subscriptions and cached notifications
- **Local Storage** - Stores your preferences and session information

No cookies are used for tracking. The web app does not have a backend beyond the ntfy API.

## When we share your information

We do not sell your information, and we do not share it for advertising or marketing. We share it only in
these cases:

- **Service providers**: with the [third-party services](#third-party-services) listed above, as far as needed
  to deliver the service (for example push notifications, phone calls, emails and payments).
- **Legal process**: with law enforcement or other parties, when we receive valid legal process that requires
  it (for example a subpoena or a court order). We disclose only the data that the legal process covers. Law
  enforcement and legal requests should be sent to [legal@mail.ntfy.sh](mailto:legal@mail.ntfy.sh), see the
  [contact page](contact.md#law-enforcement-and-legal-requests).
- **Abuse**: when we investigate abuse of the service (such as spam, phishing, malware delivery or attacks on
  the service), we may report it to law enforcement or to the providers concerned, including the data
  needed to act on the report.

## Logs and backups

We keep server logs and backups to secure the service, to detect, investigate and prevent abuse (such as spam,
phishing, malware delivery and attacks on the service), and to restore the service after a failure. For users in
the EU/EEA and UK, our legal basis for this is our legitimate interest in operating a secure, abuse-free service
(Art. 6(1)(f) GDPR).

- **Server logs** (described [above](#technical-information)) are kept for up to 60 days, including in backups,
  and then deleted.
- **Database backups** (accounts, access tokens, and the message cache) are taken hourly and kept for up to
  14 days, and then deleted.
- **Deletion and backups**: when you delete your account or data, it is removed from our live systems right away.
  Copies in backups are not edited individually; they are deleted when the backup expires. Backups are
  encrypted, access to them is restricted, and they are used only to restore the service or to investigate abuse.
- **Legal preservation**: when we receive a valid legal request (for example, a preservation request from law
  enforcement), or when needed to investigate a specific abuse case, we may preserve specific data beyond
  these periods for as long as that request or case requires (see also
  [When we share your information](#when-we-share-your-information)).

You have the right to object to this processing on grounds relating to your particular situation (see
[Your rights](#your-rights)). Because the logs serve to protect the service and other users against abuse, we
may continue to keep them where we have compelling legitimate grounds to do so.

## Data retention

| Data type              | Retention period                                  |
|------------------------|---------------------------------------------------|
| Messages               | 12 hours (configurable by server operators)       |
| Attachments            | 3 hours (configurable by server operators)        |
| User accounts          | Until you delete your account                     |
| Access tokens          | Until you revoke them or delete your account      |
| Email addresses        | Until you remove them or delete your account      |
| Phone numbers          | Until you remove them or delete your account      |
| Web push subscriptions | 60 days of inactivity, then automatically removed |
| Mobile device registrations | Until the app unregisters or FCM reports the app as uninstalled; registrations still using FCM topics are removed after 30 days of inactivity |
| Server logs (IP, URL)  | Up to 60 days, including backups                  |
| Database backups       | Up to 14 days                                     |

## Self-hosting

If you prefer complete control over your data, you can [self-host your own ntfy server](install.md). 
When self-hosting:

- You control all data storage and retention
- You can choose whether to use Firebase, Twilio, email delivery, or any other integrations
- No data is shared with ntfy.sh or any third party (unless you configure those integrations)

The server and all apps are fully open source:

- Server: [github.com/binwiederhier/ntfy](https://github.com/binwiederhier/ntfy)
- Android app: [github.com/binwiederhier/ntfy-android](https://github.com/binwiederhier/ntfy-android)
- iOS app: [github.com/binwiederhier/ntfy-ios](https://github.com/binwiederhier/ntfy-ios)

## Data security

- All connections to ntfy.sh are encrypted using TLS/HTTPS
- Passwords are hashed using bcrypt before storage
- Access tokens are generated using cryptographically secure random values
- Server logs do not contain the text of messages sent in the request body. Messages published via URL query
  parameters (e.g. `?message=...`) appear in the request logs as part of the URL; publish in the body to avoid this

## Your rights

You have the right to:

- **Access** - View your account information and data
- **Delete** - Delete your account and associated data via the web app (copies in backups expire as described
  in [Logs and backups](#logs-and-backups))
- **Export** - Your messages are available via the API while cached
- **Object** - Object to processing based on our legitimate interests, such as logging for abuse prevention
  (see [Logs and backups](#logs-and-backups))

To delete your account, use the account settings in the web app or contact us.

## Changes to this policy

We may update this privacy policy from time to time. Changes will be posted on this page with an updated 
"Last updated" date. You may also review all changes in the [Git history](https://github.com/binwiederhier/ntfy/commits/main/docs/privacy.md). 

For significant changes, we may provide additional notice on Discord/Matrix or through the
[announcements](https://ntfy.sh/announcements) ntfy topic.

## Contact

ntfy LLC operates the ntfy.sh service and is the data controller for the personal information described in this
policy. The ntfy Android app is published on Google Play by Philipp C. Heckel, the sole member of ntfy LLC.

For privacy-related inquiries, please email [privacy@mail.ntfy.sh](mailto:privacy@mail.ntfy.sh).

For all other contact options, see the [contact page](contact.md).
