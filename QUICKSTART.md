# AwaitOK quick setup

Use Docker Compose v2 on Linux or Docker Desktop on macOS. Run as a
non-root user. No Go installation, repository checkout or registry login
is required for a downloaded bundle. To pull the image from GHCR instead, see
[Docker and Compose](https://github.com/stehled/awaitok/blob/main/docs/docker.md#install-from-ghcr).

![Proposal, review and delivery](docs/assets/flow.svg)

## 1. Load a build

Choose linux-amd64 for x86-64 or linux-arm64 for Apple Silicon and ARM64.
Use `docker version --format '{{.Server.Arch}}'` to check the Docker host.
Download the matching .tar and .tar.sha256 from a published release or
unzip the matching artifact from a successful [Build & Release run](https://github.com/stehled/awaitok/actions/workflows/release.yml). Use a trusted
source. Checksums detect corruption. For a published release, also download the
matching .tar.sigstore.json file and verify the archive with Cosign before
extracting it. Set archive to the downloaded .tar filename.

```sh
identity=https://github.com/stehled/awaitok/.github/workflows/release.yml@refs/heads/main
cosign verify-blob --bundle "$archive.sigstore.json" --certificate-identity "$identity" --certificate-oidc-issuer https://token.actions.githubusercontent.com "$archive"
```

Run from a fresh directory containing just one matching bundle.

```sh
shasum -a 256 -c awaitok-*.tar.sha256
tar xf awaitok-*.tar
cd awaitok-*-linux-*/
shasum -a 256 -c SHA256SUMS
docker load -i awaitok.tar.gz
cp .env.example .env
printf 'AWAITOK_UID=%s\nAWAITOK_GID=%s\n' "$(id -u)" "$(id -g)" >> .env
docker compose run --rm setup version
```

On Linux you may substitute `sha256sum` for `shasum -a 256`.
Expect the version in build.json. To try the disposable demo first, run
`docker compose --profile demo up demo` and visit http://localhost:8081/.
Stop it with Ctrl+C before continuing. Demo data is temporary.

## 2. Initialize a private instance

```sh
umask 077
docker compose run --rm setup
docker compose run --rm awaitok doctor /install/config/deployment.json
docker compose up -d --no-build --wait awaitok
docker compose ps
```

Expect warnings for missing identity keys and the example executor.
The service should become healthy. This verifies the process and SQLite.
The production service publishes no host ports. Login remains disabled.

For interactive setup use `docker compose run --rm setup setup` instead
of the first setup command and accept /install as the container directory.
Rerunning setup preserves configuration and keys. Restore missing keys
from backup. Never commit secrets, data, backups or .env.

## 3. Connect the gateway and executor

Edit config/deployment.json. Set the two hosts, audiences, issuer, pinned
RSA keys and role subjects. Replace the sample Connection destination.
Give public/awaitok-ml-dsa-44.pub to the executor. Keep secrets/ private.
The config/actions.d directory holds the pinned contract files.
See the [production guide](https://github.com/stehled/awaitok/blob/main/docs/production.md).

```sh
docker compose run --rm awaitok validate /install/config/deployment.json
docker compose restart awaitok
docker compose exec -T awaitok /awaitok healthcheck /install/config/deployment.json
```

Expect propose_note_create and a successful healthcheck. The MCP client URL
is https://mcp.example.org/mcp with your configured hostname. The UI has
a separate hostname and login.

If setup reports permission denied, check ownership and UID/GID in .env.
For an unhealthy container run `docker compose logs awaitok` and repeat
doctor. Stop with `docker compose down`. Keep the installation directory
when upgrading. Never unpack a new bundle over an existing installation.
