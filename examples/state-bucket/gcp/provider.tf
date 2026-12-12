terraform {
  required_version = ">= 1.10"

  required_providers {
    google = {
      source  = "hashicorp/google"
      version = "~> 7.0"
    }
  }

  # Bootstrap with local state, then move into the bucket this module made:
  #
  # backend "gcs" {
  #   bucket = "acme-tf-states"
  #   prefix = "bootstrap/state-bucket"
  # }
}

provider "google" {
  project = var.project
  region  = var.region
}
