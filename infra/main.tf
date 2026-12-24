# The app stack, applied only by the deploy workflow. The roles it runs with
# are in bootstrap/, a separate root that the owner applies.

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

locals {
  # The name the deploy role and the permissions boundary allow.
  archive_bucket = "${var.project}-archive-${data.aws_caller_identity.current.account_id}"
}
