terraform {
  required_version = ">= 1.10"

  required_providers {
    aws = {
      source  = "hashicorp/aws"
      version = "~> 6.0"
    }
  }

  # This module creates the bucket its own state would live in, so it starts
  # with local state. Once it has applied, add the block below, re-run
  # `terraform init -migrate-state`, and commit it.
  #
  # backend "s3" {
  #   bucket       = "acme-tf-states"
  #   key          = "bootstrap/state-bucket/terraform.tfstate"
  #   region       = "eu-west-1"
  #   use_lockfile = true
  # }
}

provider "aws" {
  region = var.region
}
