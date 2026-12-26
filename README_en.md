<div align="center">

# SunnyRegister

**A GPT account registration and management tool for accounts you own and authorized testing environments**

[![CI](https://github.com/pxygit/SunnyRegister/actions/workflows/ci.yml/badge.svg)](https://github.com/pxygit/SunnyRegister/actions/workflows/ci.yml)
[![License](https://img.shields.io/badge/license-MIT-10b981.svg)](./LICENSE)
[![Go](https://img.shields.io/badge/Go-1.23%2B-00ADD8?logo=go&logoColor=white)](https://go.dev/)
[![React](https://img.shields.io/badge/React-19-61DAFB?logo=react&logoColor=111111)](https://react.dev/)
[![Python](https://img.shields.io/badge/Python-3.12%2B-3776AB?logo=python&logoColor=white)](https://www.python.org/)
[![PostgreSQL](https://img.shields.io/badge/PostgreSQL-16-4169E1?logo=postgresql&logoColor=white)](https://www.postgresql.org/)
[![Docker](https://img.shields.io/badge/Docker-Compose-2496ED?logo=docker&logoColor=white)](https://docs.docker.com/compose/)
[![Playwright](https://img.shields.io/badge/Playwright-1.61%2B-2EAD33?logo=playwright&logoColor=white)](https://playwright.dev/)
[![FastAPI](https://img.shields.io/badge/FastAPI-0.110%2B-009688?logo=fastapi&logoColor=white)](https://fastapi.tiangolo.com/)
[![GSAP](https://img.shields.io/badge/GSAP-3-88CE02?logo=greensock&logoColor=111111)](https://gsap.com/)

[简体中文](./README.md) | [English](./README_en.md)

[Features](#features) · [Quick Start](#quick-start) · [Deployment](#deployment-guides) · [Security](./SECURITY.md) · [MIT License](./LICENSE)

</div>

## Overview

SunnyRegister provides a unified web console for managing mailboxes, phone numbers, proxies, registration tasks, sessions, and reverse-proxy integrations. Registration and login workflows are executed by an isolated browser automation worker.

## Technology Stack

- **Frontend**: React, TypeScript, Vite, GSAP
- **Backend**: Go, GORM, PostgreSQL
- **Automation worker**: Python, FastAPI, curl_cffi, Playwright, Camoufox
- **Deployment**: Docker Compose, Xvfb, noVNC

## Features

- Outlook mailbox pool import, grouping, status management, and mail retrieval
- Batch GPT account registration or login with concurrency controls and live logs
- HTTP/TLS protocol-first registration without loading page assets; currently available for Register ChatGPT Only, with challenge-triggered fallback limited to a Camoufox headless browser while the existing background and visible browser modes remain unchanged
- Self-managed phone pool plus SMSBower and SMSPool integrations
- Registration proxy pool, connectivity checks, and outbound proxy controls
- Session, access token, and account metadata management and export
- sub2api configuration, target group selection, and account import
- Payment Management includes GoPay, MoMo, PayPal, direct card payments and [Protocol Pay](./docs/paycore.md). Protocol Pay uses a separate PayCore v1 service for quotes, order submission, status updates and cancellation.
- Simplified Chinese / English and Light / Dark modes

### Payment methods by country

Enable proxies tagged for payment probes and check their country assignments. In Account Management, select one or more accounts, choose Payment Probe, then select the countries to check. Use Free Trial starts off each time. Enabling it includes a promotion in the request. A zero, positive or missing amount does not change the method verdict.

Open the Payment Methods cell to inspect the measured exit, currency, checkout type and methods for each country. The probe creates a Plus checkout session and reads its published methods without submitting a payment. A listed method does not guarantee transaction approval. New provider identifiers remain searchable. Hover over a method to inspect its original identifier and source.

If the exit cannot be verified, the country differs or the inventory is inconclusive, previously reported methods for that country appear only as history. Unselected countries retain their results. Task counts cover only the current selection. Update both the Go service and Python worker together and probe legacy country records again to verify their exits.

## Supported Platforms

- Windows 10/11
- Mainstream Linux distributions; Ubuntu 22.04/24.04 is recommended
- Docker Desktop or Linux Docker Engine with Docker Compose v2

Visible browsers run through Xvfb in Linux containers. noVNC is intended for temporary troubleshooting only and must not be exposed directly to the internet.

## Quick Start

### Docker (recommended)

Windows:

```powershell
powershell -ExecutionPolicy Bypass -File .\scripts\docker-up.ps1
```

Linux:

```bash
bash scripts/docker-up.sh
```

Open [http://127.0.0.1:8000](http://127.0.0.1:8000) after startup.

### Linux production deployment

```bash
cp .env.production.example .env
# Configure your domain and review the production settings
nano .env
./scripts/deploy-production.sh
```

Production binds to `127.0.0.1:8000` by default. Publish it through a controlled HTTPS reverse proxy or tunnel.

### Native deployment

Windows:

```powershell
powershell -ExecutionPolicy Bypass -File .\scripts\setup-windows.ps1
powershell -ExecutionPolicy Bypass -File .\scripts\start-windows.ps1
```

Linux:

```bash
bash scripts/setup-linux.sh
bash scripts/start-linux.sh
```

## Deployment Guides

- [Docker deployment](./docs/DOCKER_DEPLOY.md)
- [Windows / Linux native deployment](./docs/NATIVE_DEPLOY.md)
- [Linux production deployment](./docs/PRODUCTION_DEPLOY.md)
- [PostgreSQL deployment and SQLite migration](./docs/POSTGRESQL_MIGRATION.md)

## Notes

- Never commit `.env`, `secrets/`, `data/`, databases, exports, logs, or backups.
- PostgreSQL may contain mailbox credentials, OAuth tokens, and sessions. Encrypt production disks and off-site backups.
- Public deployments require HTTPS, strong administrator credentials, and access controls. Do not expose ports `8000`, `8765`, `5900`, or `6080` directly.
- Configure proxy, mailbox, and SMS provider credentials after deployment. Never post them in source code, issues, or public logs.
- A concurrency value of 1 is recommended for browser tasks on a 2-core, 4 GB server.
- Report security issues privately according to [SECURITY.md](./SECURITY.md).

## Disclaimer

This project is intended solely for lawful account administration, automation testing, and technical research. It is not affiliated with or endorsed by OpenAI, Microsoft, SMSBower, SMSPool, sub2api, or any other third-party provider. Users must have authorization for every account, mailbox, phone number, proxy, and external service they use, and must comply with applicable laws and service terms.

The software is provided as-is, without any guarantee of availability, registration success, or permanent compatibility with third-party APIs. Users are solely responsible for account restrictions, data loss, service charges, compliance risks, and other consequences arising from its use, modification, or deployment.

## License

SunnyRegister is released under the [MIT License](./LICENSE).
