# GoatFlow on TrueNAS SCALE

GoatFlow is published in the official TrueNAS Apps **Community** catalog for TrueNAS SCALE 24.10+:

- **Catalog page:** https://apps.truenas.com/catalog/goatflow_community/
- **Upstream app definition:** https://github.com/truenas/apps/tree/master/ix-dev/community/goatflow

## Installing

1. In TrueNAS SCALE, open **Apps → Discover**, search for **GoatFlow** in the `community` train, and click **Install**.
2. Set database/Redis passwords, an **Initial Admin Password** (applied once on first start for `root@localhost`), a **JWT Secret**, a 64-hex-character **Application Secure Key** (`openssl rand -hex 32`), and **Base URL** (e.g. `http://<truenas-ip>:30696` for local HTTP or `https://helpdesk.example.com` behind a reverse proxy).
3. Authentication cookie security (`GOATFLOW_AUTH_SESSION_SECURE`) automatically follows the `Base URL` scheme (`false` for `http://`, `true` for `https://`).
4. Optional runtime variables such as `GOATFLOW_EMAIL_SMTP_*` can be added under **Additional Environment Variables** (see [docs/configuration.md](../configuration.md)).

New GoatFlow container tags published to `ghcr.io/goatkit/goatflow` are picked up automatically by TrueNAS's catalog automation; template changes belong in [`truenas/apps`](https://github.com/truenas/apps).
