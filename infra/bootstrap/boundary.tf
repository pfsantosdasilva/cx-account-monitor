# The permissions boundary of every role the pipeline creates. It grants
# nothing: it caps what those roles can do, so that a pipeline able to write
# role policies cannot write itself an administrator.
data "aws_iam_policy_document" "boundary" {
  statement {
    sid       = "Logs"
    actions   = ["logs:CreateLogStream", "logs:PutLogEvents"]
    resources = ["arn:aws:logs:${local.arn_suffix}:log-group:/aws/lambda/${var.project}*"]
  }

  statement {
    sid = "Table"
    actions = [
      "dynamodb:DescribeTable", "dynamodb:GetItem", "dynamodb:Query",
      "dynamodb:PutItem", "dynamodb:UpdateItem", "dynamodb:DeleteItem", "dynamodb:ConditionCheckItem",
    ]
    resources = ["arn:aws:dynamodb:${local.arn_suffix}:table/${var.project}*"] # indexes included
  }

  statement {
    sid = "Queues"
    actions = [
      "sqs:SendMessage", "sqs:ReceiveMessage", "sqs:DeleteMessage",
      "sqs:GetQueueAttributes", "sqs:GetQueueUrl",
    ]
    resources = ["arn:aws:sqs:${local.arn_suffix}:${var.project}*"]
  }

  statement {
    sid       = "Archive"
    actions   = ["s3:PutObject"]
    resources = ["arn:aws:s3:::${local.archive_bucket}/raw/*"]
  }

  statement {
    sid       = "PublishEvents"
    actions   = ["events:PutEvents"]
    resources = [local.bus_arn]
  }

  statement {
    sid       = "Secrets"
    actions   = ["ssm:GetParameter", "ssm:GetParameters"]
    resources = ["arn:aws:ssm:${local.arn_suffix}:parameter/${var.project}/*"]
  }

  statement {
    sid       = "DecryptSecrets"
    actions   = ["kms:Decrypt"]
    resources = ["arn:aws:kms:${local.arn_suffix}:key/*"]
    condition {
      test     = "StringEquals"
      variable = "kms:ViaService"
      values   = ["ssm.${var.region}.amazonaws.com"]
    }
  }

  # EventBridge Scheduler starts the evaluator and the simulator.
  statement {
    sid       = "InvokeScheduled"
    actions   = ["lambda:InvokeFunction"]
    resources = ["arn:aws:lambda:${local.arn_suffix}:function:${var.project}*"]
  }
}
