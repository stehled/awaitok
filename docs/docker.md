# Docker and Compose

For a downloaded build follow [quick setup](../QUICKSTART.md). For a
disposable preview use the [demo](demo.md). The server needs Docker Compose
v2 and one file, [compose.yaml](../compose.yaml). It needs no checkout.

## Install from GHCR

Run in a new directory on a Unix host.

```sh
umask 077
curl -fsSLO https://raw.githubusercontent.com/stehled/awaitok/main/compose.yaml
printf 'AWAITOK_IMAGE=ghcr.io/stehled/awaitok:dev\nAWAITOK_HOME=./runtime\nAWAITOK_UID=%s\nAWAITOK_GID=%s\n' "$(id -u)" "$(id -g)" > .env
mkdir -p runtime
docker compose pull
docker compose run --rm setup
docker compose run --rm awaitok doctor /install/config/deployment.json
docker compose up -d --wait
docker compose logs awaitok
```

## Update

[Back up](backup.md) first, then

```sh
docker compose pull && docker compose up -d
```

## Image tags

The [release workflow](../.github/workflows/release.yml) tests, scans, signs
and publishes images for amd64 and arm64.

| Tag | Moves | Published |
| --- | --- | --- |
| `dev` | With every successful build of `main` | Automatically |
| `sha-<12 hex digits>` | Never | Automatically with `dev` |
| `<major>.<minor>.<patch>` | Never | When a versioned image is published |
| `<major>.<minor>` | With stable releases in that series | When a stable image is published |
| `latest` | Only when explicitly selected | Optional for stable releases |

Compose defaults to `dev`. To control upgrades, set `AWAITOK_IMAGE` in
`.env` to a published commit tag or a digest. To find the current multi-platform
digest, run `docker buildx imagetools inspect ghcr.io/stehled/awaitok:dev`
and append the full top-level `Digest` value (including `sha256:`) to
`ghcr.io/stehled/awaitok@`.

### Image retention

The [cleanup workflow](../.github/workflows/cleanup.yml) runs every Monday. It
removes `build-*` helper tags older than 7 days and commit images older than 90
days, including their platform images and signatures. It keeps `dev`, `latest`,
versioned images and the digest pinned in the Kubernetes example. Pin production
to a versioned image or mirror the commit image to your own registry, because a
pinned commit tag or digest stops being pullable once its image is removed.

Scheduled runs only list what they would delete. Review a run's summary, then
set the repository variable `AWAITOK_GHCR_CLEANUP=true` to start deleting. The
package must grant this repository the Admin role under **Manage Actions
access**.

## Build from a checkout

```sh
export AWAITOK_IMAGE=awaitok:local
docker compose -f compose.yaml -f compose.build.yaml build awaitok
```

Run setup and start the service in the same shell. Skip `docker compose pull` for this local build.

## Container layout

The [image](../Dockerfile) contains a static binary, license and CA certificates.
[Compose](../compose.yaml) drops capabilities and defaults to UID/GID 65532.
Only setup writes configuration and keys. Serve mounts config and secrets
read-only and stores `awaitok.db` and `files/` under `/install/data`. The setup service runs
offline. To select hosts and issuer interactively run
`docker compose run --rm setup setup` with /install as the root.

The sample starts with empty identity keys. It accepts no logins and
publishes no production ports. Configure the [gateway, executor and
monitoring](production.md) before use. For the standalone binary run
`awaitok setup --non-interactive --dir PATH` then set AWAITOK_DATA_DIR
to PATH/data for serve, backup and doctor. Pass PATH/config/deployment.json
to serve, doctor and validate. Setup stores absolute private key paths.
