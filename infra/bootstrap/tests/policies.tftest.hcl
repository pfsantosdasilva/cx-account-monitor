# Offline: the account lookups are overridden and nothing is applied, so this
# needs neither credentials nor network access to AWS.

provider "aws" {
  region                      = "us-east-1"
  access_key                  = "test"
  secret_key                  = "test"
  skip_credentials_validation = true
  skip_metadata_api_check     = true
  skip_requesting_account_id  = true
}

override_data {
  target = data.aws_caller_identity.current
  values = { account_id = "000000000000" }
}

override_data {
  target = data.aws_iam_openid_connect_provider.github
  values = { arn = "arn:aws:iam::000000000000:oidc-provider/token.actions.githubusercontent.com" }
}

run "policies" {
  command = plan

  assert {
    condition     = length(data.aws_iam_policy_document.deploy.minified_json) <= 10240
    error_message = "The deploy policy is over the 10,240 characters IAM allows inline."
  }

  assert {
    condition     = length(data.aws_iam_policy_document.boundary.minified_json) <= 6144
    error_message = "The boundary is over the 6,144 characters of a managed policy."
  }

  assert {
    condition = alltrue([
      for name, subject in { deploy = "environment:prod", plan = "pull_request" } :
      jsondecode(data.aws_iam_policy_document.trust[name].json).Statement[0].Condition.StringEquals["token.actions.githubusercontent.com:sub"] == "${var.github_sub_prefix}:${subject}"
    ])
    error_message = "A role trusts something other than its one GitHub subject."
  }

  # Creating a role or writing its policy without the boundary would let the
  # pipeline give itself any permission.
  assert {
    condition = alltrue([
      for s in jsondecode(data.aws_iam_policy_document.deploy.json).Statement :
      try(s.Condition.StringEquals["iam:PermissionsBoundary"], "") == local.boundary_arn
      if s.Effect == "Allow" && length(setintersection(flatten([s.Action]), ["iam:*", "iam:CreateRole", "iam:PutRolePolicy", "iam:AttachRolePolicy", "iam:PutRolePermissionsBoundary"])) > 0
    ])
    error_message = "The deploy role can grant permissions without the boundary."
  }

  # The statement names that may match any resource are listed one by one.
  assert {
    condition = toset([
      for s in jsondecode(data.aws_iam_policy_document.deploy.json).Statement :
      s.Sid if s.Effect == "Allow" && contains(flatten([s.Resource]), "*")
    ]) == toset(["Describe", "AcmRequestCertificate"])
    error_message = "A new deploy statement allows every resource."
  }

  assert {
    condition = alltrue([
      for s in jsondecode(data.aws_iam_policy_document.boundary.json).Statement :
      !contains(flatten([s.Resource]), "*") && length([for a in flatten([s.Action]) : a if strcontains(a, "*") || startswith(a, "iam:")]) == 0
    ])
    error_message = "The boundary must name its actions and resources, and no IAM action."
  }
}
