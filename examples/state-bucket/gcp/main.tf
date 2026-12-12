variable "project" {
  type        = string
  description = "Project that owns the bucket."
}

variable "region" {
  type        = string
  description = "Region to create the bucket in."
}

variable "bucket" {
  type        = string
  description = "Globally unique name for the state bucket."
}

variable "noncurrent_version_days" {
  type        = number
  default     = 90
  description = "How long superseded state versions are kept before deletion."
}

resource "google_storage_bucket" "state" {
  name     = var.bucket
  location = var.region

  # The gcs backend overwrites the state object on every apply; versioning is
  # the only way back from a bad one.
  versioning {
    enabled = true
  }

  # State is plaintext credentials and private addresses. IAM only, never ACLs,
  # and never public.
  uniform_bucket_level_access = true
  public_access_prevention    = "enforced"

  # Without this, every apply of every workspace accumulates a version forever.
  lifecycle_rule {
    condition {
      days_since_noncurrent_time = var.noncurrent_version_days
    }
    action {
      type = "Delete"
    }
  }

  lifecycle {
    prevent_destroy = true
  }
}

# The gcs backend appends <workspace>.tfstate to its prefix, so the default
# workspace's object is <prefix>/default.tfstate. The backend takes the prefix,
# not the object name.
output "backend_block" {
  description = "Paste this into the modules that should use this bucket."
  value       = <<-EOT
    backend "gcs" {
      bucket = "${google_storage_bucket.state.name}"
      prefix = "<workspace>"
    }
  EOT
}
