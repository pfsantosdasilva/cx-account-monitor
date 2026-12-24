resource "aws_sqs_queue" "telemetry" {
  name                    = "${var.project}-telemetry"
  sqs_managed_sse_enabled = true

  # The worker's dedupe markers are kept long enough for messages of this age
  # (maxQueueTime in internal/store/dynamo): change both together.
  message_retention_seconds = 4 * 24 * 60 * 60

  # AWS recommends 6 times the function timeout plus the batching window, or a
  # slow batch is delivered again while it is still being processed.
  visibility_timeout_seconds = 6 * var.worker_timeout_seconds + var.worker_batching_window_seconds

  receive_wait_time_seconds = 20

  redrive_policy = jsonencode({
    deadLetterTargetArn = aws_sqs_queue.telemetry_dlq.arn
    maxReceiveCount     = 3
  })
}

# The age of a message counts from when it was first queued, so its time here is
# what is left of the 14 days.
resource "aws_sqs_queue" "telemetry_dlq" {
  name                      = "${var.project}-telemetry-dlq"
  sqs_managed_sse_enabled   = true
  message_retention_seconds = 14 * 24 * 60 * 60 # the maximum
}

resource "aws_sqs_queue_redrive_allow_policy" "telemetry_dlq" {
  queue_url = aws_sqs_queue.telemetry_dlq.id
  redrive_allow_policy = jsonencode({
    redrivePermission = "byQueue"
    sourceQueueArns   = [aws_sqs_queue.telemetry.arn]
  })
}
