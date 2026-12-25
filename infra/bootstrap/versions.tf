terraform {
  required_version = ">= 1.10"

  required_providers {
    aws = {
      source  = "hashicorp/aws"
      version = "~> 6.0"
    }
  }

  # Own state key: the deploy role created here must never be able to change
  # itself, so CI (which uses that role) never touches this root.
  # Partial configuration: `make bootstrap-init` passes bucket and region.
  backend "s3" {
    key          = "cx-account-monitor/bootstrap.tfstate"
    use_lockfile = true
    encrypt      = true
  }
}
