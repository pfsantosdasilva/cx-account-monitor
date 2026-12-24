terraform {
  required_version = ">= 1.10"

  required_providers {
    aws = {
      source  = "hashicorp/aws"
      version = "~> 6.0"
    }
  }

  # Partial configuration: the bucket and region are passed at init, so that no
  # account ID is stored in the repo.
  backend "s3" {
    key          = "cx-account-monitor/prod.tfstate"
    use_lockfile = true
    encrypt      = true
  }
}
