variable "region" {
  type    = string
  default = "us-east-1"
}

variable "project" {
  type    = string
  default = "cx-account-monitor"
}

variable "worker_timeout_seconds" {
  type        = number
  default     = 60
  description = "Timeout of the worker function: a batch of 10 events may take 5 s each, plus 10 s for the archive."
}

variable "worker_batching_window_seconds" {
  type        = number
  default     = 20
  description = "How long the worker waits to fill a batch. Fuller batches mean fewer archive objects."
}
