# Offline: the account lookup is overridden and nothing is applied, so this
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

run "storage" {
  command = plan

  # The names and keys the Go code uses (internal/store/dynamo/table.go).
  assert {
    condition = (
      aws_dynamodb_table.main.hash_key == "pk" && aws_dynamodb_table.main.range_key == "sk" &&
      one(aws_dynamodb_table.main.ttl).attribute_name == "expires_at" && one(aws_dynamodb_table.main.ttl).enabled &&
      one(aws_dynamodb_table.main.global_secondary_index).name == "gsi1" &&
      one(aws_dynamodb_table.main.global_secondary_index).projection_type == "KEYS_ONLY" &&
      [for k in one(aws_dynamodb_table.main.global_secondary_index).key_schema : "${k.attribute_name}:${k.key_type}"] == ["gsi1pk:HASH", "gsi1sk:RANGE"]
    )
    error_message = "The table differs from the one the Go code expects."
  }

  assert {
    condition     = aws_dynamodb_table.main.billing_mode == "PAY_PER_REQUEST"
    error_message = "Provisioned capacity costs money while idle."
  }

  # maxQueueTime in internal/store/dynamo/metrics.go is 4 days.
  assert {
    condition     = aws_sqs_queue.telemetry.message_retention_seconds == 345600
    error_message = "Queue retention and the dedupe marker lifetime must change together."
  }

  assert {
    condition     = aws_sqs_queue.telemetry.visibility_timeout_seconds >= 6 * var.worker_timeout_seconds
    error_message = "The visibility timeout must be at least 6 times the worker timeout."
  }

  assert {
    condition     = aws_sqs_queue.telemetry_dlq.message_retention_seconds > aws_sqs_queue.telemetry.message_retention_seconds
    error_message = "Dead letters must outlive the queue they come from."
  }

  assert {
    condition = alltrue([
      aws_s3_bucket_public_access_block.archive.block_public_acls,
      aws_s3_bucket_public_access_block.archive.block_public_policy,
      aws_s3_bucket_public_access_block.archive.ignore_public_acls,
      aws_s3_bucket_public_access_block.archive.restrict_public_buckets,
    ])
    error_message = "The archive must not be public."
  }

  assert {
    condition = (
      one(aws_s3_bucket_lifecycle_configuration.archive.rule).status == "Enabled" &&
      one(one(aws_s3_bucket_lifecycle_configuration.archive.rule).expiration).days == 8 &&
      one(one(aws_s3_bucket_lifecycle_configuration.archive.rule).filter).prefix == "raw/"
    )
    error_message = "Raw events must expire after 8 days."
  }

  # The deploy role and the boundary in bootstrap/ allow exactly this name.
  assert {
    condition     = aws_s3_bucket.archive.bucket == "cx-account-monitor-archive-000000000000"
    error_message = "The archive bucket name is not the one the roles allow."
  }
}
