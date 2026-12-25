# The GitHub Actions roles of this project. Applied by the owner, never by CI.

provider "aws" {
  region = var.region

  default_tags {
    tags = {
      project    = var.project
      managed_by = "terraform"
    }
  }
}

data "aws_caller_identity" "current" {}

# Shared by every project in the account, and created by the first one.
data "aws_iam_openid_connect_provider" "github" {
  url = "https://token.actions.githubusercontent.com"
}

locals {
  account_id     = data.aws_caller_identity.current.account_id
  oidc_arn       = data.aws_iam_openid_connect_provider.github.arn
  state_bucket   = "paulofsantos-tfstate-${local.account_id}"
  archive_bucket = "${var.project}-archive-${local.account_id}"
  arn_suffix     = "${var.region}:${local.account_id}"
  bus_arn        = "arn:aws:events:${local.arn_suffix}:event-bus/cx-bus"

  # Written out, not read from the resources: the policies name the roles they
  # belong to, and are known before anything exists.
  deploy_role_arn = "arn:aws:iam::${local.account_id}:role/${var.project}-deploy"
  plan_role_arn   = "arn:aws:iam::${local.account_id}:role/${var.project}-plan"
  boundary_arn    = "arn:aws:iam::${local.account_id}:policy/${var.project}-boundary"

  # Roles of the app stack end in -role. The two roles above do not, so they
  # stay out of reach of their own pipeline.
  app_roles_arn = "arn:aws:iam::${local.account_id}:role/${var.project}-*-role"
}

data "aws_iam_policy_document" "trust" {
  for_each = {
    deploy = "environment:prod" # only jobs approved for the prod environment
    plan   = "pull_request"
  }

  statement {
    actions = ["sts:AssumeRoleWithWebIdentity"]
    principals {
      type        = "Federated"
      identifiers = [local.oidc_arn]
    }
    condition {
      test     = "StringEquals"
      variable = "token.actions.githubusercontent.com:aud"
      values   = ["sts.amazonaws.com"]
    }
    condition {
      test     = "StringEquals"
      variable = "token.actions.githubusercontent.com:sub"
      values   = ["${var.github_sub_prefix}:${each.value}"]
    }
  }
}

resource "aws_iam_role" "deploy" {
  name                 = "${var.project}-deploy"
  assume_role_policy   = data.aws_iam_policy_document.trust["deploy"].json
  max_session_duration = 3600
}

resource "aws_iam_role_policy" "deploy" {
  name   = "deploy"
  role   = aws_iam_role.deploy.id
  policy = data.aws_iam_policy_document.deploy.json
}

resource "aws_iam_role" "plan" {
  name                 = "${var.project}-plan"
  assume_role_policy   = data.aws_iam_policy_document.trust["plan"].json
  max_session_duration = 3600
}

# Pull request plans run with -lock=false, so this role needs no write access.
resource "aws_iam_role_policy_attachment" "plan_readonly" {
  role       = aws_iam_role.plan.name
  policy_arn = "arn:aws:iam::aws:policy/ReadOnlyAccess"
}

resource "aws_iam_role_policy" "plan_deny" {
  name   = "deny-secrets-and-data"
  role   = aws_iam_role.plan.id
  policy = data.aws_iam_policy_document.plan_deny.json
}

resource "aws_iam_policy" "boundary" {
  name        = "${var.project}-boundary"
  description = "The most any Lambda or schedule role of ${var.project} can do."
  policy      = data.aws_iam_policy_document.boundary.json
}
