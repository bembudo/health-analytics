# Health-Analytics

`health-analytics` is a small Go daemon that periodically checks endpoints and reports the result. It supports four kinds of checks:

- **HTTP checks** request a URL and verify the status code.
- **DNS checks** send a DNS query to a resolver and verify the response code (rcode).
- **Certificate checks** read a TLS certificate and fail when it is close to expiry.
- **TCP checks** open a TCP connection to a `host:port` and verify that the port accepts it.

When a [healthchecks.io](https://healthchecks.io/) callback is configured, the daemon pings it after every check: the callback URL on success, and the same URL with `/fail` appended on failure. Your monitoring service then alerts you on explicit failures and when pings are past your configured grace period.

## Installation

Health Analytics provides an installation script that automatically detects your system architecture and installs the appropriate binary.

### Supported Architectures

- `amd64` — 64-bit x86 systems
- `arm64` — 64-bit ARM systems
- `armv7` — 32-bit ARM systems

### Install

Run the following command from your terminal:

```bash
curl -sSL "https://raw.githubusercontent.com/bembudo/health-analytics/main/install.sh" | bash
```

The installation script downloads and installs the appropriate Health Analytics binary for your system. It installs to `/opt/health-analytics` by default, or to the directory of an existing install. Set `INSTALL_DIR` to choose another location. The service starts only when `HEALTH_ANALYTICS_SECRET_KEY` is configured, so follow the [Secret Key](#secret-key) steps first if this is a new install.

Once installed, refer to the [Configuration](#configuration) section to configure your monitors.


## Use Cases

- Confirm that self-hosted services are reachable and return a healthy status.
- Confirm that a DNS resolver, answers queries for a name you care about.
- Confirm that a name does not resolve, such as a blocklisted domain or a retired hostname, by using `NXDOMAIN`.
- Confirm that DNS over TLS (DoT) works on a resolver's port 853.
- Confirm that a TCP port accepts connections, for example a DNS server's TCP 53 or an SSH port. This is separate from UDP DNS checks.

## Running

The daemon reads `config.yaml` from its current working directory, so run it from the directory that contains the file.



The daemon checks `config.yaml` every 5 seconds. When the file changes, it reloads the config and starts, stops, or restarts only the monitors whose settings changed. If the new file is invalid, the daemon logs a warning and keeps the previous config.

Results are printed to stdout with a timestamp, for example `SUCCESS`, `FAILURE`, `ERROR`, or `WARNING`.

## Secret Key

Secrets stored in the database, currently the SMTP password and the OpenRouter API key, are encrypted with AES-256-GCM. The key comes from the `HEALTH_ANALYTICS_SECRET_KEY` environment variable. It must be 32 random bytes encoded in base64. The daemon refuses to start without it, and the key is never written to `config.yaml` or the database.

### Generate a Key

Run this once and save the output:

```bash
openssl rand -base64 32
```

The result is 44 characters ending in `=`. Use the generated value, not a key you type yourself.

### Place the Key on systemd

Store the key in a root-only environment file. Keeping it out of the unit file means `systemctl show` doesn't display it.

1. Create the file with root-only permissions, then add the key:

   ```bash
   sudo install -m 600 -o root -g root /dev/null /etc/health-analytics.env
   sudo nano /etc/health-analytics.env
   ```

   Add one line, replacing the placeholder with your key:

   ```
   HEALTH_ANALYTICS_SECRET_KEY=paste-your-key-here
   ```

2. Point the service at the file with a drop-in, then restart:

   ```bash
   sudo mkdir -p /etc/systemd/system/health-analytics.service.d
   printf '[Service]\nEnvironmentFile=/etc/health-analytics.env\n' | sudo tee /etc/systemd/system/health-analytics.service.d/override.conf
   sudo systemctl daemon-reload
   sudo systemctl restart health-analytics
   ```

3. Confirm the daemon started:

   ```bash
   sudo systemctl status health-analytics
   sudo journalctl -u health-analytics -n 20 --no-pager
   ```

   A missing key shows `HEALTH_ANALYTICS_SECRET_KEY is not set`. A healthy start shows `Dashboard listening on http://localhost:8080`.

### Run Without systemd

Export the key in the same shell before starting the daemon:

```bash
export HEALTH_ANALYTICS_SECRET_KEY="paste-your-key-here"
./health-analytics-daemon
```

### Key Rules

- Keep a copy in a password manager. If the key is lost or changed, the saved SMTP password and OpenRouter API key cannot be decrypted. Re-enter them under Settings.
- Turning on two-factor sign-in does not create a key. The key must already be in place, or the daemon will not start.
- Changing the key has the same effect as losing it.

## Web Dashboard

![Health Analytics dashboard](docs/dashboard.jpg)

The daemon serves a Grafana-style dashboard. It shows:

- Totals for HTTP, DNS, Certificate, and TCP checks, with passed and failed counts. Large numbers use thousands separators (for example `46,932`). Each card also shows how many endpoints of that type are in `config.yaml`, and the count updates when you add or remove endpoints.
- One row per endpoint with its status, ping time in milliseconds (HTTP, DNS, and TCP), a latency trend, days remaining and expiry date (certificate checks), and last check time.

Click a totals card to show only that check type, or click it again to clear. The endpoint table also has filters for type, status, and last checked. The page updates in place on each refresh, without reloading.

Check results are stored in a SQLite database, so totals and history survive restarts.

### Settings

Select **Settings** in the dashboard header to open the settings page. It has five sections:

- **Account & password:** change your password. The same password rules apply as at first login.
- **Email setup:** SMTP server, port, encryption (STARTTLS, SSL/TLS, or none), username, password, and the From address. **Test connection** runs each step (connect, TLS, login, sender) and shows which one fails and how long it took, without sending mail. **Send test email to my address** delivers a real message to your account address. The SMTP password is encrypted in the SQLite database and never shown again.
- **Two-factor sign-in:** add an email address to your account, then turn on two-factor sign-in. Turning it on emails a six-digit code that you must enter to confirm. After that, each password sign-in emails a new code. Codes expire after 10 minutes, and the code is rejected after five wrong attempts.
- **Data retention:** how many days of check history to keep. The default is 30. Older check results are deleted every hour and right after you save. Dashboard totals are kept in a separate running count, so they keep growing after old history is deleted. The same section sets **Report retention**, which defaults to 365 days and controls how long saved reports and trend analyses are kept.
- **AI analysis:** your OpenRouter API key and model ID, used by Trend analysis on the Reports page. See [Trend Analysis](#trend-analysis-openrouter).

The settings page also links to the project on GitHub.

### Login

The dashboard requires a login. The first time you open it, sign in with username `admin` and password `admin`. You must then choose a new password, which must be at least 8 characters. Sessions last 24 hours.

### Dashboard Options

These keys sit at the top level of `config.yaml`.

| Key | Required | Default | Description |
| --- | --- | --- | --- |
| `database` | No | `health-analytics.db` | Path to the SQLite database file that stores check results and user accounts. |
| `dashboard.port` | No | `8080` | TCP port the dashboard listens on. Must be between 1 and 65535. |
| `dashboard.refresh rate` | No | `10s` | How often the page refreshes. Must be at least `5s` and a multiple of `5s`. |

```yaml
database: "health-analytics.db"
dashboard:
  port: 8080
  refresh rate: "10s"
```

Changes to `dashboard` settings take effect within 5 seconds, like other config changes. Changing `port` moves the dashboard to the new port.

## Ping History

On the dashboard, the Trend column shows a sparkline for each HTTP, DNS, and TCP endpoint. Click the sparkline to open that endpoint's ping history. It shows a line graph with milliseconds on the vertical axis and clock times on the horizontal axis. Each check is plotted at the time it ran, and hovering over a point shows its time and ping. It also shows a table of each check with its time, the interval since the previous check, its result, and its ping. Use the tabs to choose the last hour, 6 hours, 24 hours, or 7 days. The summary and graph use every check in the range. The graph shows the average ping for each time slice, one minute for the last hour or 6 hours, 5 minutes for 24 hours, and one hour for 7 days, and hovering shows the minimum and maximum for that slice. The table lists 50 checks per page, newest first, with Newer and Older links to move through the range. Failed checks appear as DOWN with no ping. Certificate checks do not have ping times and are not shown here.

## Update Check

Health Analytics checks the latest GitHub release every 6 hours. When a newer version than the one running is available, the dashboard header shows an **Update available** link to the release page. The header shows the running version. Builds made from source report `dev` and are not compared.

## Reports

![Health Analytics reports page](docs/health-analytics-reports.jpg)

Open **Reports** in the dashboard header. The Reports page has three parts:

- **Generate report:** counts total, passed, and failed checks for HTTP, DNS, Certificate, and TCP checks over the last week, month, quarter, or year. The report is saved, emailed to your account address, and can be reviewed later from the saved list.
- **Trend analysis (AI):** see below.
- **Saved reports:** every saved report and trend analysis, with its email status.

![Checks by type in a saved report](docs/Health-analytics-reports-statistic.png)

A period cannot be longer than your data retention (Settings, Data retention, default 30 days). Longer periods are disabled in the menu. Saved reports are deleted after the report retention period (Settings, Data retention, default 365 days).

### Trend Analysis (OpenRouter)

Trend analysis sends latency statistics to an AI model through [OpenRouter](https://openrouter.ai) and saves the written analysis as a report.

1. Create an API key at [openrouter.ai/keys](https://openrouter.ai/keys).
2. Choose a model ID from [openrouter.ai/models](https://openrouter.ai/models). The default is `deepseek/deepseek-v4.1-flash-1017`, which is pre-filled. Change it if you prefer another model.
3. Open **Settings**, then **AI analysis**. Paste the key, check the model ID, then select **Save AI analysis settings**.
4. Select **Test OpenRouter connection**. It sends a short test message and reports whether the key and model work.
5. Open **Reports**, choose a period, and select **Run trend analysis**. The analysis runs in the background. The Reports page lists it under **Trend analysis in progress or failed** while it runs, or if it fails, with the reason. When a run finishes, the page shows a notice with a link to the result. A finished analysis appears under **Saved trend analyses** and is not listed as a job. Longer periods take longer because the AI has more data to read. The analysis is saved and not emailed.
6. To email it, open the saved analysis under **Saved trend analyses** and select **Email this analysis to my address**. You can email the same analysis more than once. Only the latest email status is kept.

![Latency statistics by endpoint in a trend analysis](docs/Health-analytics-trend-analysis-statistic-view.jpg)

![AI review in a trend analysis](docs/Health-analytics-trend-analysis-AI-Review.jpg)

The key is encrypted with `HEALTH_ANALYTICS_SECRET_KEY` before it is stored, the same as the SMTP password, and it is never shown again. Enter it once in Settings. It is not read from `config.yaml`.

Before anything leaves the machine, the daemon summarizes each HTTP, DNS, and TCP endpoint over the period. The summary covers the number of checks and failures, min, median, p95, max, and mean latency, and the change between the first and second half of the recorded checks in the period. Raw check rows are not sent. Certificate checks are not included. Your check targets and latency figures do leave the machine for the chosen model, so pick a model you trust with that data.

## Configuration Reference

The config file has the top-level key `endpoints`, which is a list of checks. It can also set global options such as `retries` that apply to every endpoint.

```yaml
retries: 1
retry interval: "5s"
endpoints:
  - url: "https://example.com"
    alias: "example"
    healthcheck callback url: "https://healthchecks.example.com/ping/<uuid>"
    refresh rate: "1m"
    expected status: [200, 204]
```

### Global Options

These keys sit at the top level of `config.yaml`, next to `endpoints`, and apply to every endpoint.

| Key | Required | Default | Description |
| --- | --- | --- | --- |
| `retries` | No | `0` | How many extra attempts to make after a failed check before reporting it. Each retry runs the same check. A failure sends `/fail` only after the last attempt fails. Must not be negative. |
| `retry interval` | No | `5s` | How long to wait between attempts, as a Go duration. Must not be negative. Only used when `retries` is greater than zero. |

With `retries` set, each check can take up to `(retries + 1) × attempt time` plus `retries × retry interval`. An HTTP or DNS attempt can take up to 20s, for example an HTTP HEAD request followed by a GET, or a DoT dial followed by a read. A TCP attempt takes up to its `tcp.timeout`. This must be less than every endpoint's `refresh rate`, or the daemon refuses to load the config.

### Common Options

| Key | Required | Default | Description |
| --- | --- | --- | --- |
| `url` | Yes | None | The URL to request for HTTP checks, the resolver to query for DNS checks, or the `host:port` to connect to for TCP checks. |
| `alias` | No | Empty | A display name used in logs. If empty, logs show the `url`. |
| `refresh rate` | Yes | None | How often to run the check, as a Go duration such as `30s`, `5m`, or `1h`. Must be greater than zero. |
| `healthcheck callback url` | No | Empty | A URL that receives a GET request after each check. On success the URL is pinged as-is. On failure `/fail` is appended to the path (for example `.../ping/<uuid>/fail`). |

### HTTP Options

| Key | Required | Default | Description |
| --- | --- | --- | --- |
| `expected status` | No | `200` to `299` | A list of status codes that count as healthy. Each value must be between 100 and 599. |
| `insecure skip verify` | No | `false` | Set to `true` to skip TLS certificate verification for this HTTP check. Use it only for hosts with a certificate your system does not trust, such as a self-signed Proxmox certificate. The healthcheck callback still verifies certificates. Not allowed with a `dns:` block. |

HTTP requests time out after 10 seconds. Each check sends a HEAD request first and retries with GET if the server answers `405 Method Not Allowed` or `501 Not Implemented`, because some servers (for example Proxmox) reject HEAD.

### DNS Options

Add a `dns:` block to make an endpoint a DNS check. When this block is present, `expected status` is ignored and `url` is the resolver.

```yaml
  - url: "1.1.1.1:53"
    alias: "DNS"
    refresh rate: "30s"
    dns:
      query-name: "example.com"
      query-type: "A"
      expected-rcode: "NOERROR"
```

| Key | Required | Default | Allowed values |
| --- | --- | --- | --- |
| `dns.query-name` | Yes | None | The domain name to query, sent exactly as written. A trailing dot is optional. |
| `dns.query-type` | No | `A` | `A`, `AAAA`, `CNAME`, `MX`, `NS`, `TXT` (not case-sensitive). |
| `dns.expected-rcode` | No | `NOERROR` | `NOERROR`, `FORMERR`, `SERVFAIL`, `NXDOMAIN`, `NOTIMP`, `REFUSED` (not case-sensitive). |

### Resolver Address Formats

The `url` for a DNS check accepts these forms:

- `10.10.0.138`: plain DNS over UDP on port 53.
- `10.10.0.138:5353`: plain DNS over UDP on a custom port.
- `tls://10.10.0.138`: DNS over TLS on port 853.
- `tls://dns.example.com:8853`: DNS over TLS on a custom port.
- IPv6 addresses work in brackets, for example `[2001:db8::1]:53` or `tls://[2001:db8::1]`.

DNS queries time out after 10 seconds.

### TCP Options

Add a `tcp:` block to check only that a TCP port accepts a connection. The check does not send any application data, so it says nothing about the service behind the port. Use a separate HTTP, DNS, or other check for that. When this block is present, `expected status` is ignored and `url` must be `host:port`.

```yaml
  - url: "192.168.0.125:53"
    alias: "Technitium TCP"
    refresh rate: "1m"
    tcp:
      timeout: "3s"
      network: "tcp4"
```

| Key | Required | Default | Allowed values |
| --- | --- | --- | --- |
| `tcp.timeout` | No | `10s` | How long the connection must succeed, as a Go duration. Must not be negative. |
| `tcp.network` | No | `tcp` | `tcp` (either IP version), `tcp4` (IPv4 only), or `tcp6` (IPv6 only). Not case-sensitive. |

The `url` accepts a hostname or IP address with a port. IPv6 addresses go in brackets, for example `[2001:db8::1]:22`. A hostname is resolved first, so a DNS failure is reported as `dns`. A refused connection is reported as `connection refused`, and a connection that does not complete in time is reported as `timeout`. A `tcp:` block cannot be combined with `dns:`.

A UDP DNS check does not prove that TCP port 53 works. Add a separate `tcp:` check on port 53 if you rely on TCP.

### Certificate Options

Add a `certificate:` block to check how many days remain before a TLS certificate expires. `url` is the domain or `host:port` to connect to. The port defaults to `443`. When this block is present, `expected status` is ignored.

```yaml
  - url: "jellyfin.universalserv.xyz"
    alias: "Jellyfin cert"
    refresh rate: "12h"
    healthcheck callback url: "https://hc-ping.com/UUID"
    certificate:
      threshold days: 30
      grace period days: 1
```

| Key | Required | Default | Description |
| --- | --- | --- | --- |
| `certificate.threshold days` | Yes | None | The minimum number of days a certificate should remain valid. Must be greater than zero. |
| `certificate.grace period days` | No | `1` | Extra days added to the threshold before the check fails. Must not be negative. Set `0` to fail exactly at the threshold. |

The check fails when the leaf certificate's remaining validity is less than `threshold days` plus `grace period days`. With the example above, it fails once fewer than 31 days remain. An expired certificate also fails. The check reads the certificate only. It does not verify the chain or the hostname, so a certificate that is valid but for a different name still passes. A `certificate:` block cannot be combined with `dns:` or `tcp:`, and `insecure skip verify` is not allowed with it.

Each check logs the days remaining and the expiry date, for example `certificate has 45 days remaining (expires 2027-02-01)`. An expired certificate is logged as `expired <date>`.

## Choosing an Expected Rcode

- Use `NOERROR` (the default) for normal monitoring. The name exists and the resolver answers.
- Use `NXDOMAIN` only when the check should pass if the name is absent. Examples include blocklist checks, retired hostnames, and split-horizon checks that should not leak internal names.
- A typo in `query-name` also returns `NXDOMAIN`, so the check would pass without testing anything. Verify the name first.
- `SERVFAIL`, `REFUSED`, and timeouts all fail the check when you expect `NOERROR`.

## Setting Up Technitium

- Plain DNS: set `url` to the Technitium IP on port 53. The forwarder protocol setting in Technitium does not affect this check, because the check talks to Technitium directly.
- DNS over TLS: set `url` to `tls://<technitium-ip>:853` and make sure Technitium has a TLS certificate for its DoT listener.
- Recursion: if Technitium's "Allow Recursion Only For Private Networks" setting is on and the daemon runs off your LAN, queries are refused, and the check fails with `REFUSED`.
- Verify first: run `dig @<technitium-ip> <name>` from the machine that runs the daemon. If `dig` gets an answer, the check should pass too.

## TLS Certificates

DoT checks verify the server certificate against the system trust store. For an IP address, the certificate must list that IP as a subject alternative name. Self-signed certificates fail with an `x509` error unless the CA is installed on the machine running the daemon. HTTP checks have an `insecure skip verify` option (see HTTP Options), but DoT checks do not. There is currently no option to skip verification for DoT.

## Behaviour Notes

- Each endpoint runs on its own schedule, and the first check runs as soon as the monitor starts.
- Callbacks are pinged after every check. Failures ping `<callback>/fail` instead of the callback URL.
- A check that fails is retried according to the global `retries` setting. Each retry waits `retry interval` before running again, and a check stops retrying as soon as it passes.
- Unknown keys in `config.yaml` are rejected at load time with an error that names the key, so a misspelled key cannot silently change a check. This also applies to Gatus-only keys such as `conditions`, `alerts`, `group`, and `client`.
- TCP checks are only a connect test. They do not send or read any application data.
- DNS checks read a single UDP response of up to 512 bytes. Responses that are truncated (the TC flag is set) are not retried over TCP. This is fine for the record types listed above when the answers are small.


  ## Acknowledgements

- [healthchecks.io](https://healthchecks.io/) — For providing an excellent monitoring service and heartbeat-based monitoring infrastructure that Health Analytics integrates with.
- [Gatus](https://github.com/TwiN/gatus) — An excellent open-source monitoring project that inspired the development of Health Analytics and its approach to endpoint and DNS monitoring.

Health Analytics is an independent project and is not affiliated with either project.
