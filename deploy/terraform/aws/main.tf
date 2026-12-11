# AWS provisioning for aintercept: an S3 bucket for telemetry plus an IRSA IAM
# role the observer ServiceAccount assumes for KEYLESS writes (no static creds
# in the cluster). Assumes an existing EKS cluster with an OIDC provider.
#
# Usage:
#   terraform apply \
#     -var cluster_oidc_provider_arn=arn:aws:iam::<acct>:oidc-provider/oidc.eks.<region>.amazonaws.com/id/<id> \
#     -var cluster_oidc_provider_url=oidc.eks.<region>.amazonaws.com/id/<id> \
#     -var bucket_name=friendly-aintercept-telemetry
#
# Output `observer_role_arn` → pass as observer.serviceAccount.roleArn to Helm.

terraform {
  required_version = ">= 1.5"
  required_providers {
    aws = {
      source  = "hashicorp/aws"
      version = "~> 5.0"
    }
  }
}

provider "aws" {
  region = var.region
}

# ── Telemetry bucket ─────────────────────────────────────────────────────────
resource "aws_s3_bucket" "telemetry" {
  bucket = var.bucket_name
}

resource "aws_s3_bucket_lifecycle_configuration" "telemetry" {
  bucket = aws_s3_bucket.telemetry.id

  # retention_days for each prefix the system writes under <prefix>/, one rule each (no catch-all: S3
  # applies the shortest expiration that matches, and a catch-all would cut the audit trail's year to
  # retention_days). A new prefix gets a rule here (scripts/terraform_lifecycle_test.py checks).

  # The observers' raw files (also expire-raw-files, below: the shorter wins).
  rule {
    id     = "expire-telemetry-raw"
    status = "Enabled"
    filter {
      prefix = "${var.prefix}/raw/"
    }
    expiration {
      days = var.retention_days
    }
  }

  # The observers' schema samples (docs/SCHEMA_REPORT.md).
  rule {
    id     = "expire-telemetry-schema-samples"
    status = "Enabled"
    filter {
      prefix = "${var.prefix}/schema-samples/"
    }
    expiration {
      days = var.retention_days
    }
  }

  # Each observer's summary every 60 s (MCP observer_stats, envoy_stats).
  rule {
    id     = "expire-telemetry-observer-stats"
    status = "Enabled"
    filter {
      prefix = "${var.prefix}/observer-stats/"
    }
    expiration {
      days = var.retention_days
    }
  }

  # Envoy's access-log lines (also expire-envoy-log, below).
  rule {
    id     = "expire-telemetry-envoy-log"
    status = "Enabled"
    filter {
      prefix = "${var.prefix}/envoy-log/"
    }
    expiration {
      days = var.retention_days
    }
  }

  # The MCP audit trail (docs/MCP.md, "Audit"): who ran which tool, kept audit_retention_days. No other
  # rule matches <prefix>/audit/.
  rule {
    id     = "expire-mcp-audit"
    status = "Enabled"
    filter {
      prefix = "${var.prefix}/audit/"
    }
    expiration {
      days = var.audit_retention_days
    }
  }

  # The observers' raw files (docs/PIPELINE.md §2.1, §5.5): the workers load each within seconds,
  # and Postgres keeps the facts for the chart's retention.days; a rebuild reloads what's left.
  rule {
    id     = "expire-raw-files"
    status = "Enabled"
    filter {
      prefix = "${var.prefix}/raw/"
    }
    expiration {
      days = var.raw_retention_days
    }
  }

  # Envoy's access-log lines (docs/PIPELINE.md §2.3, MCP envoy_log): kept as long as the raw files.
  rule {
    id     = "expire-envoy-log"
    status = "Enabled"
    filter {
      prefix = "${var.prefix}/envoy-log/"
    }
    expiration {
      days = var.raw_retention_days
    }
  }
}

resource "aws_s3_bucket_public_access_block" "telemetry" {
  bucket                  = aws_s3_bucket.telemetry.id
  block_public_acls       = true
  block_public_policy     = true
  ignore_public_acls      = true
  restrict_public_buckets = true
}

# ── IRSA: IAM role the observer ServiceAccount assumes ───────────────────────
data "aws_iam_policy_document" "assume" {
  statement {
    effect  = "Allow"
    actions = ["sts:AssumeRoleWithWebIdentity"]
    principals {
      type        = "Federated"
      identifiers = [var.cluster_oidc_provider_arn]
    }
    # Scope the trust to exactly the observer ServiceAccount in its namespace.
    condition {
      test     = "StringEquals"
      variable = "${var.cluster_oidc_provider_url}:sub"
      values   = ["system:serviceaccount:${var.namespace}:${var.service_account_name}"]
    }
    condition {
      test     = "StringEquals"
      variable = "${var.cluster_oidc_provider_url}:aud"
      values   = ["sts.amazonaws.com"]
    }
  }
}

resource "aws_iam_role" "observer" {
  name               = "${var.bucket_name}-observer"
  assume_role_policy = data.aws_iam_policy_document.assume.json
}

# Least privilege: write-only to this bucket/prefix.
data "aws_iam_policy_document" "put" {
  statement {
    effect    = "Allow"
    actions   = ["s3:PutObject"]
    resources = ["${aws_s3_bucket.telemetry.arn}/${var.prefix}/*"]
  }
}

resource "aws_iam_role_policy" "observer_put" {
  name   = "s3-put-telemetry"
  role   = aws_iam_role.observer.id
  policy = data.aws_iam_policy_document.put.json
}
