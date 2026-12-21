# Docker and Compose

For a downloaded build follow [quick setup](../QUICKSTART.md). For a
disposable preview use the [demo](demo.md). The following commands build
from a checkout on a Unix host with Docker Compose v2.

```sh
umask 077
export AWAITOK_UID="$(id -u)" AWAITOK_GID="$(id -g)"
export AWAITOK_HOME="$PWD/runtime"
mkdir -p "$AWAITOK_HOME"
docker compose build awaitok
docker compose run --rm setup
docker compose run --rm awaitok doctor /install/config/deployment.json
docker compose up -d --no-build --wait awaitok
docker compose logs awaitok
```

Persist the three environment values in .env for future sessions. The
[image](../Dockerfile) contains a static binary, license and CA certificates.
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
