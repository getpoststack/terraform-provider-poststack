terraform {
  required_providers {
    poststack = {
      source  = "getpoststack/poststack"
      version = "~> 0.1.1"
    }
  }
}

# The API key can also come from the POSTSTACK_API_KEY environment variable.
# Managing API keys requires a full_access key.
provider "poststack" {
  api_key = var.poststack_api_key
}

variable "poststack_api_key" {
  type      = string
  sensitive = true
}
