output "table_name" {
  value = aws_dynamodb_table.main.name
}

output "telemetry_queue_url" {
  value = aws_sqs_queue.telemetry.url
}

output "archive_bucket" {
  value = aws_s3_bucket.archive.bucket
}
