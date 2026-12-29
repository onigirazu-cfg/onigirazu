# Infrastructure names come from CI variables; nothing about the estate is
# hard-coded in this public repository.

variable "vsphere_server" { type = string }
variable "vsphere_user" { type = string }
variable "vsphere_password" {
  type      = string
  sensitive = true
}

variable "datacenter" { type = string }
variable "cluster" { type = string }
variable "resource_pool" {
  description = "Resource pool below the cluster's root pool; empty = the root pool"
  type        = string
  default     = ""
}
variable "host" {
  description = "Host for the VMs; empty = DRS places them"
  type        = string
  default     = ""
}
variable "datastore" { type = string }
variable "network" { type = string }
variable "folder" { type = string }
variable "library" {
  description = "Content library whose [latest] items name the templates"
  type        = string
}

variable "images" {
  description = "Short OS key => content library item name"
  type        = map(string)
}

variable "run_id" {
  description = "Unique per run; part of every VM name"
  type        = string
  validation {
    condition     = can(regex("^[a-z0-9-]{1,24}$", var.run_id))
    error_message = "run_id: 1-24 chars of a-z, 0-9, -."
  }
}

variable "run_url" {
  type    = string
  default = "local run"
}

variable "e2e_password" {
  description = "One-time password of the e2e administrator"
  type        = string
  sensitive   = true
}

variable "public_key" {
  description = "One-time SSH public key for the e2e administrator"
  type        = string
}

variable "allow_from" {
  description = "Addresses WinRM accepts (Windows firewall syntax)"
  type        = string
  default     = "LocalSubnet"
}

variable "ttl_hours" {
  type    = number
  default = 3
}

variable "cpus" {
  type    = number
  default = 4
}

variable "memory_mb" {
  type    = number
  default = 8192
}
