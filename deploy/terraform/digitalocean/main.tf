# DigitalOcean provisioning for aintercept: a DOKS cluster, a Spaces bucket for
# telemetry, and a scoped Spaces access key for the observer.
#
# Spaces has no IRSA equivalent, so the observer authenticates with a static
# access key (output below) wired into the Helm release via a Secret.
#
# Usage:
#   export DIGITALOCEAN_TOKEN=dop_v1_...
#   export SPACES_ACCESS_KEY_ID=...        # a Spaces key with bucket-create rights
#   export SPACES_SECRET_ACCESS_KEY=...    # (Spaces keys are separate from the API token)
#   terraform init && terraform apply

terraform {
  required_version = ">= 1.5"
  required_providers {
    digitalocean = {
      source  = "digitalocean/digitalocean"
      version = "~> 2.43"
    }
  }
}

provider "digitalocean" {
  # Reads DIGITALOCEAN_TOKEN from the environment.
  # Spaces bucket management uses the spaces keys below.
  spaces_access_id  = var.spaces_access_id
  spaces_secret_key = var.spaces_secret_key
}

# ── Telemetry bucket (DigitalOcean Space) ────────────────────────────────────
resource "digitalocean_spaces_bucket" "telemetry" {
  name   = var.bucket_name
  region = var.region
  acl    = "private"

  # retention_days for each prefix the system writes under <prefix>/, one rule each (no catch-all: the
  # shortest expiration that matches wins, and a catch-all would cut the audit trail's year to
  # retention_days). A new prefix gets a rule here (scripts/terraform_lifecycle_test.py checks).

  # The observers' raw files (also expire-raw-files, below: the shorter wins).
  lifecycle_rule {
    id      = "expire-telemetry-raw"
    enabled = true
    prefix  = "${var.prefix}/raw/"
    expiration {
      days = var.retention_days
    }
  }

  # The observers' schema samples (docs/SCHEMA_REPORT.md).
  lifecycle_rule {
    id      = "expire-telemetry-schema-samples"
    enabled = true
    prefix  = "${var.prefix}/schema-samples/"
    expiration {
      days = var.retention_days
    }
  }

  # Each observer's summary every 60 s (MCP observer_stats, envoy_stats).
  lifecycle_rule {
    id      = "expire-telemetry-observer-stats"
    enabled = true
    prefix  = "${var.prefix}/observer-stats/"
    expiration {
      days = var.retention_days
    }
  }

  # Envoy's access-log lines (also expire-envoy-log, below).
  lifecycle_rule {
    id      = "expire-telemetry-envoy-log"
    enabled = true
    prefix  = "${var.prefix}/envoy-log/"
    expiration {
      days = var.retention_days
    }
  }

  # The MCP audit trail (docs/MCP.md, "Audit"): who ran which tool, kept audit_retention_days. No other
  # rule matches <prefix>/audit/.
  lifecycle_rule {
    id      = "expire-mcp-audit"
    enabled = true
    prefix  = "${var.prefix}/audit/"
    expiration {
      days = var.audit_retention_days
    }
  }

  # The observers' raw files (docs/PIPELINE.md §2.1, §5.5): the workers load each within seconds,
  # and Postgres keeps the facts for the chart's retention.days; a rebuild reloads what's left.
  lifecycle_rule {
    id      = "expire-raw-files"
    enabled = true
    prefix  = "${var.prefix}/raw/"
    expiration {
      days = var.raw_retention_days
    }
  }

  # Envoy's access-log lines (docs/PIPELINE.md §2.3, MCP envoy_log): kept as long as the raw files.
  lifecycle_rule {
    id      = "expire-envoy-log"
    enabled = true
    prefix  = "${var.prefix}/envoy-log/"
    expiration {
      days = var.raw_retention_days
    }
  }
}

# ── DOKS cluster ─────────────────────────────────────────────────────────────
resource "digitalocean_kubernetes_cluster" "aintercept" {
  name    = var.cluster_name
  region  = var.region
  version = var.k8s_version

  node_pool {
    name       = "default"
    size       = var.node_size
    node_count = var.node_count
    auto_scale = true
    min_nodes  = var.node_count
    max_nodes  = var.node_max
  }
}

# NOTE: Spaces access keys scoped to a single bucket are created via the DO API
# (doctl spaces keys create) or the cloud console; the Terraform provider does
# not yet manage per-bucket Spaces keys. The DEPLOY_DOKS.md quickstart mints one
# with doctl and passes it to Helm. This module provisions the bucket + cluster;
# the scoped key is a one-line doctl step documented in the quickstart.
