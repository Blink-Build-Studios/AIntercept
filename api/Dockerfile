# The query API (api/) and the built web UI (ui/), served together: the UI at /,
# the API at /api/v1, one origin. FastAPI over Postgres, and a call's raw member
# from the object store (docs/PIPELINE.md §6,
# deploy/helm/aintercept/templates/api.yaml).
#
# Build from the repository root (the UI is part of the image):
#   docker build -f api/Dockerfile -t <registry>/aintercept-api:<tag> .

# The UI's production build (`vite build`), with the lockfile and release-age rules
# the repo uses everywhere (ui/pnpm-workspace.yaml). Static files, the same on
# every platform: built once, natively.
# digest published 2026-11-24
FROM --platform=$BUILDPLATFORM node:24.22.3-bookworm-slim@sha256:873f586f3794f52281bd039bf02c048a0be08fde619338f9941bad1eb6b34530 AS ui
RUN corepack enable && corepack prepare pnpm@10.24.0 --activate
WORKDIR /ui
COPY ui/package.json ui/pnpm-lock.yaml ui/pnpm-workspace.yaml ./
RUN pnpm install --frozen-lockfile
COPY ui/ ./
RUN pnpm build

# digest published 2026-11-24
FROM python:3.13.18-slim-bookworm@sha256:f0fa218d5b06f9b9235024fa061cde2cb141f726de52134471053d2d9b5324a3 AS build
RUN pip install --no-cache-dir uv==0.11.9
WORKDIR /app
COPY api/pyproject.toml api/uv.lock ./
RUN uv sync --locked --no-dev --no-install-project
COPY api/src ./src
RUN uv sync --locked --no-dev --no-editable

# digest published 2026-11-24
FROM python:3.13.18-slim-bookworm@sha256:f0fa218d5b06f9b9235024fa061cde2cb141f726de52134471053d2d9b5324a3
COPY --from=build /app/.venv /app/.venv
COPY --from=ui /ui/dist /app/ui
ENV PATH=/app/.venv/bin:$PATH PYTHONDONTWRITEBYTECODE=1 PYTHONUNBUFFERED=1 AINTERCEPT_UI_DIR=/app/ui
WORKDIR /app
USER 65532:65532
ENTRYPOINT ["python", "-m", "aintercept_api.serve", "--host", "0.0.0.0", "--port", "8787"]
