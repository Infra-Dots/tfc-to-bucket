variable "bucket" {
  type        = string
  description = "Globally unique name for the state bucket."
}

variable "region" {
  type        = string
  description = "Region to create the bucket in."
}

variable "noncurrent_version_days" {
  type        = number
  default     = 90
  description = "How long superseded state versions are kept before deletion."
}

resource "aws_s3_bucket" "state" {
  bucket = var.bucket

  # A bucket holding state should never be destroyable by accident.
  lifecycle {
    prevent_destroy = true
  }
}

# The single most important setting here: every apply overwrites the state
# object, and versioning is the only way back from a bad one.
resource "aws_s3_bucket_versioning" "state" {
  bucket = aws_s3_bucket.state.id

  versioning_configuration {
    status = "Enabled"
  }
}

resource "aws_s3_bucket_server_side_encryption_configuration" "state" {
  bucket = aws_s3_bucket.state.id

  rule {
    apply_server_side_encryption_by_default {
      sse_algorithm = "AES256"
    }
    bucket_key_enabled = true
  }
}

# State is plaintext credentials and private addresses. Nothing about it is public.
resource "aws_s3_bucket_public_access_block" "state" {
  bucket = aws_s3_bucket.state.id

  block_public_acls       = true
  block_public_policy     = true
  ignore_public_acls      = true
  restrict_public_buckets = true
}

# Without this, every apply of every workspace accumulates a version forever.
resource "aws_s3_bucket_lifecycle_configuration" "state" {
  bucket = aws_s3_bucket.state.id

  rule {
    id     = "expire-old-state-versions"
    status = "Enabled"

    filter {}

    noncurrent_version_expiration {
      noncurrent_days = var.noncurrent_version_days
    }

    abort_incomplete_multipart_upload {
      days_after_initiation = 7
    }
  }

  depends_on = [aws_s3_bucket_versioning.state]
}

# No DynamoDB table: the s3 backend's `use_lockfile = true` locks with an
# object in this bucket (Terraform >= 1.10), so there is nothing else to run.

output "backend_block" {
  description = "Paste this into the modules that should use this bucket."
  value       = <<-EOT
    backend "s3" {
      bucket       = "${aws_s3_bucket.state.id}"
      key          = "<workspace>/terraform.tfstate"
      region       = "${var.region}"
      use_lockfile = true
    }
  EOT
}
