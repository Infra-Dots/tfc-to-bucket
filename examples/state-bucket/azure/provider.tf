terraform {
  required_version = ">= 1.10"

  required_providers {
    azurerm = {
      source  = "hashicorp/azurerm"
      version = "~> 4.0"
    }
  }

  # Bootstrap with local state, then move into the container this module made:
  #
  # backend "azurerm" {
  #   storage_account_name = "acmetfstates"
  #   container_name       = "tfstate"
  #   key                  = "bootstrap/state-bucket/terraform.tfstate"
  #   use_azuread_auth     = true
  # }
}

provider "azurerm" {
  features {}
}
