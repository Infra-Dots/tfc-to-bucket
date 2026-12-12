variable "resource_group" {
  type        = string
  default     = "tfstate"
  description = "Resource group to hold the storage account."
}

variable "location" {
  type        = string
  description = "Azure region."
}

variable "storage_account" {
  type        = string
  description = "Globally unique storage account name (3-24 lowercase alphanumerics)."
}

variable "noncurrent_version_days" {
  type        = number
  default     = 90
  description = "How long superseded state versions are kept before deletion."
}

resource "azurerm_resource_group" "state" {
  name     = var.resource_group
  location = var.location
}

resource "azurerm_storage_account" "state" {
  name                     = var.storage_account
  resource_group_name      = azurerm_resource_group.state.name
  location                 = azurerm_resource_group.state.location
  account_tier             = "Standard"
  account_replication_type = "GRS"
  min_tls_version          = "TLS1_2"

  # State is plaintext credentials and private addresses.
  allow_nested_items_to_be_public = false
  https_traffic_only_enabled      = true

  # `use_azuread_auth = true` in the backend authenticates with your identity
  # rather than the account key, so the key can stay switched off entirely.
  shared_access_key_enabled = false

  blob_properties {
    # The backend overwrites the blob on every apply; versioning is the only
    # way back from a bad one.
    versioning_enabled = true

    delete_retention_policy {
      days = var.noncurrent_version_days
    }
  }

  lifecycle {
    prevent_destroy = true
  }
}

resource "azurerm_storage_container" "state" {
  name                  = "tfstate"
  storage_account_id    = azurerm_storage_account.state.id
  container_access_type = "private"
}

# With shared_access_key_enabled = false, whoever runs terraform needs the
# "Storage Blob Data Contributor" role on this container — the account's RBAC
# owner role is not enough to read blobs.

output "backend_block" {
  description = "Paste this into the modules that should use this container."
  value       = <<-EOT
    backend "azurerm" {
      storage_account_name = "${azurerm_storage_account.state.name}"
      container_name       = "${azurerm_storage_container.state.name}"
      key                  = "<workspace>/terraform.tfstate"
      use_azuread_auth     = true
    }
  EOT
}
