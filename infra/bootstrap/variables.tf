variable "region" {
  type    = string
  default = "us-east-1"
}

variable "project" {
  type    = string
  default = "cx-account-monitor"
}

# The repo uses GitHub's immutable OIDC subject (owner and repo IDs), so a
# renamed or re-created repo cannot take over these roles. The owner login is
# still part of it, so renaming the GitHub account needs a new apply. Check with:
#   gh api repos/<owner>/<repo>/actions/oidc/customization/sub
variable "github_sub_prefix" {
  type    = string
  default = "repo:pfsantosdasilva@196186770/cx-account-monitor@1506198816"
}
