# What deploy.yml may do: manage this project's resources and nothing else.
# Resources are matched by the project prefix wherever AWS allows it.
data "aws_iam_policy_document" "deploy" {
  statement {
    sid       = "Lambda"
    actions   = ["lambda:*"]
    resources = ["arn:aws:lambda:${local.arn_suffix}:function:${var.project}*"]
  }

  # Event source mappings have their own ARN (a random UUID), not the function name.
  statement {
    sid = "LambdaEventSourceMappings"
    actions = [
      "lambda:CreateEventSourceMapping", "lambda:UpdateEventSourceMapping", "lambda:DeleteEventSourceMapping",
      "lambda:GetEventSourceMapping", "lambda:TagResource", "lambda:UntagResource", "lambda:ListTags",
    ]
    resources = ["arn:aws:lambda:${local.arn_suffix}:event-source-mapping:*"]
  }

  # cx-bus belongs to another project: it is looked up here, never changed.
  statement {
    sid       = "EventBusLookup"
    actions   = ["events:DescribeEventBus", "events:ListTagsForResource"]
    resources = [local.bus_arn]
  }

  statement {
    sid       = "Schedules"
    actions   = ["scheduler:CreateSchedule", "scheduler:UpdateSchedule", "scheduler:DeleteSchedule", "scheduler:GetSchedule"]
    resources = ["arn:aws:scheduler:${local.arn_suffix}:schedule/default/${var.project}*"]
  }

  statement {
    sid = "LogGroups"
    actions = [
      "logs:CreateLogGroup", "logs:DeleteLogGroup", "logs:PutRetentionPolicy", "logs:DeleteRetentionPolicy",
      "logs:TagResource", "logs:UntagResource", "logs:ListTagsForResource",
    ]
    resources = ["arn:aws:logs:${local.arn_suffix}:log-group:/aws/lambda/${var.project}*"]
  }

  # Calls without resource-level permissions.
  statement {
    sid       = "Describe"
    actions   = ["logs:DescribeLogGroups", "cloudwatch:DescribeAlarms", "dynamodb:DescribeLimits", "sts:GetCallerIdentity"]
    resources = ["*"]
  }

  statement {
    sid       = "Sqs"
    actions   = ["sqs:*"]
    resources = ["arn:aws:sqs:${local.arn_suffix}:${var.project}*"]
  }

  statement {
    sid       = "DynamoDb"
    actions   = ["dynamodb:*"]
    resources = ["arn:aws:dynamodb:${local.arn_suffix}:table/${var.project}*"]
  }

  # The bucket itself, not the raw events in it.
  statement {
    sid = "ArchiveBucket"
    actions = [
      "s3:CreateBucket", "s3:DeleteBucket", "s3:ListBucket", "s3:GetBucket*", "s3:PutBucket*",
      "s3:GetAccelerateConfiguration", "s3:GetEncryptionConfiguration", "s3:PutEncryptionConfiguration",
      "s3:GetLifecycleConfiguration", "s3:PutLifecycleConfiguration", "s3:GetReplicationConfiguration",
      "s3:TagResource", "s3:UntagResource", "s3:ListTagsForResource",
    ]
    resources = ["arn:aws:s3:::${local.archive_bucket}"]
  }

  # API IDs are generated, so the APIs cannot be matched by name. The role is
  # still limited to API Gateway in this account and region.
  statement {
    sid = "ApiGatewayV2"
    actions = [
      "apigateway:GET", "apigateway:POST", "apigateway:PUT", "apigateway:PATCH", "apigateway:DELETE",
      "apigateway:TagResource", "apigateway:UntagResource",
    ]
    resources = [
      "arn:aws:apigateway:${var.region}::/apis",
      "arn:aws:apigateway:${var.region}::/apis/*",
      "arn:aws:apigateway:${var.region}::/tags/*",
      "arn:aws:apigateway:${var.region}::/domainnames",
      "arn:aws:apigateway:${var.region}::/domainnames/*", # includes API mappings
    ]
  }

  statement {
    sid = "AcmCertificates"
    actions = [
      "acm:DescribeCertificate", "acm:DeleteCertificate", "acm:ListTagsForCertificate",
      "acm:AddTagsToCertificate", "acm:RemoveTagsFromCertificate",
    ]
    resources = ["arn:aws:acm:${local.arn_suffix}:certificate/*"]
  }

  # RequestCertificate has no resource-level permissions, so it is limited by
  # condition: only our own domain, only DNS validation.
  statement {
    sid       = "AcmRequestCertificate"
    actions   = ["acm:RequestCertificate"]
    resources = ["*"]
    condition {
      test     = "ForAllValues:StringLike"
      variable = "acm:DomainNames"
      values   = ["*.paulofsantos.com"]
    }
    condition {
      test     = "StringEquals"
      variable = "acm:ValidationMethod"
      values   = ["DNS"]
    }
  }

  statement {
    sid = "CloudWatchAlarms"
    actions = [
      "cloudwatch:PutMetricAlarm", "cloudwatch:DeleteAlarms", "cloudwatch:ListTagsForResource",
      "cloudwatch:TagResource", "cloudwatch:UntagResource",
    ]
    resources = ["arn:aws:cloudwatch:${local.arn_suffix}:alarm:${var.project}*"]
  }

  statement {
    sid = "SnsAlertTopic"
    actions = [
      "sns:CreateTopic", "sns:DeleteTopic", "sns:GetTopicAttributes", "sns:SetTopicAttributes",
      "sns:Subscribe", "sns:Unsubscribe", "sns:GetSubscriptionAttributes", "sns:SetSubscriptionAttributes",
      "sns:ListSubscriptionsByTopic", "sns:TagResource", "sns:UntagResource", "sns:ListTagsForResource",
    ]
    resources = ["arn:aws:sns:${local.arn_suffix}:${var.project}*"]
  }

  statement {
    sid = "ProjectBudget"
    actions = [
      "budgets:ViewBudget", "budgets:ModifyBudget",
      "budgets:ListTagsForResource", "budgets:TagResource", "budgets:UntagResource",
    ]
    resources = ["arn:aws:budgets::${local.account_id}:budget/${var.project}-*"]
  }

  statement {
    sid = "AppRoles"
    actions = [
      "iam:DeleteRole", "iam:GetRole", "iam:UpdateRole", "iam:UpdateAssumeRolePolicy",
      "iam:TagRole", "iam:UntagRole", "iam:ListRoleTags", "iam:DeleteRolePolicy", "iam:GetRolePolicy",
      "iam:ListRolePolicies", "iam:ListAttachedRolePolicies", "iam:ListInstanceProfilesForRole",
    ]
    resources = [local.app_roles_arn]
  }

  # A role can be created, or given permissions, only with the boundary on it.
  statement {
    sid       = "AppRolesWithinBoundary"
    actions   = ["iam:CreateRole", "iam:PutRolePolicy"]
    resources = [local.app_roles_arn]
    condition {
      test     = "StringEquals"
      variable = "iam:PermissionsBoundary"
      values   = [local.boundary_arn]
    }
  }

  statement {
    sid       = "PassAppRoles"
    actions   = ["iam:PassRole"]
    resources = [local.app_roles_arn]
    condition {
      test     = "StringEquals"
      variable = "iam:PassedToService"
      values   = ["lambda.amazonaws.com", "scheduler.amazonaws.com"]
    }
  }

  statement {
    sid       = "StateBucketList"
    actions   = ["s3:ListBucket", "s3:GetBucketLocation"]
    resources = ["arn:aws:s3:::${local.state_bucket}"]
  }

  statement {
    sid       = "StateObjects"
    actions   = ["s3:GetObject", "s3:PutObject", "s3:DeleteObject"]
    resources = ["arn:aws:s3:::${local.state_bucket}/${var.project}/*"]
  }

  # An explicit deny wins over anything above: the pipeline cannot rewrite the
  # bootstrap state, its own roles, the boundary or the OIDC provider.
  statement {
    sid       = "ProtectBootstrapState"
    effect    = "Deny"
    actions   = ["s3:PutObject", "s3:DeleteObject"]
    resources = ["arn:aws:s3:::${local.state_bucket}/${var.project}/bootstrap.tfstate*"]
  }

  statement {
    sid       = "ProtectBootstrapIam"
    effect    = "Deny"
    actions   = ["iam:*"]
    resources = [local.deploy_role_arn, local.plan_role_arn, local.boundary_arn, local.oidc_arn]
  }
}
