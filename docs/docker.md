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

GitHub creates a new package as private. Either make it public in the package
settings or run `docker login ghcr.io` on the server with a token limited to
`read:packages`.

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
| `0.1.0` | Never | By a manual run with a version |
| `0.1`, `latest` | With releases | By a manual run |

Pin a version or sha tag in `.env` to choose when a server changes. Compose
defaults to `dev`.

## Build from a checkout

```sh
docker compose -f compose.yaml -f compose.build.yaml build awaitok
export AWAITOK_IMAGE=awaitok:local
```

The other commands then use the local image.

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
