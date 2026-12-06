# Install with Docker

Docker runs the server and the agent in containers. This is handy if your server already uses Docker for everything else.

> **Status:** the Docker files are included but have not yet been tested on a real Docker host. The direct install ([Linux](/docs/install-linux)) is the tested way. Please report anything that doesn't work.

## Build the images (owner of Ulmetry)

The images are built from the Ulmetry source (the repository is private, so build them yourself and push them to your own registry):

```bash Linux / macOS / Windows (Docker Desktop)
docker compose build
docker tag ulmetry/server registry.example.com/ulmetry/server:1.0.0
docker tag ulmetry/agent  registry.example.com/ulmetry/agent:1.0.0
docker push registry.example.com/ulmetry/server:1.0.0
docker push registry.example.com/ulmetry/agent:1.0.0
```

## Start the server

From the folder with `docker-compose.yml`:

```bash Linux / Windows (Docker Desktop)
docker compose up -d server
docker compose run --rm server init -data /data -email you@example.com
```

`init` prints your password and an ingest key. The dashboard is at `http://localhost:8080` (or the server's IP address). Data lives in the `ulmetry-data` volume, and backups go to `/data/backups` inside it.

Settings are environment variables in `docker-compose.yml`, for example:

```yaml docker-compose.yml
services:
  server:
    environment:
      ULM_PUBLIC_URL: https://app.example.com
      ULM_BACKUP_DIR: /data/backups
      ULM_SMTP_HOST: smtp.example.com
```

## Start the agent (Linux Docker hosts)

On each Linux machine to watch, with an ingest key:

```bash Linux
ULM_API_KEY=ulm_YOUR_KEY docker compose up -d agent
```

The agent container uses the host's network and process list, and reads `/proc`, `/sys`, `/var/log` and the Docker socket read-only, so it reports the machine, not the container.

## Useful Docker commands

```bash Linux / Windows (Docker Desktop)
docker compose ps                 # what is running
docker compose logs -f server     # follow the server log
docker compose restart server     # restart after changing settings
docker compose pull && docker compose up -d   # upgrade to new images
```
