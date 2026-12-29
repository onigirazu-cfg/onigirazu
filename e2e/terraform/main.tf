terraform {
  required_version = ">= 1.6"
  required_providers {
    vsphere = {
      source  = "vmware/vsphere"
      version = "~> 2.16"
    }
  }
}

provider "vsphere" {
  vsphere_server       = var.vsphere_server
  user                 = var.vsphere_user
  password             = var.vsphere_password
  allow_unverified_ssl = true
}

data "vsphere_datacenter" "dc" {
  name = var.datacenter
}

data "vsphere_compute_cluster" "cluster" {
  name          = var.cluster
  datacenter_id = data.vsphere_datacenter.dc.id
}

# for an account that may read the root pool but not place VMs in it
data "vsphere_resource_pool" "pool" {
  count         = var.resource_pool == "" ? 0 : 1
  name          = "${var.cluster}/Resources/${var.resource_pool}"
  datacenter_id = data.vsphere_datacenter.dc.id
}

# only for a cluster without DRS: DRS may start a VM on another host, and the
# provider then moves it back, which needs Resource.ColdMigrate
data "vsphere_host" "host" {
  count         = var.host == "" ? 0 : 1
  name          = var.host
  datacenter_id = data.vsphere_datacenter.dc.id
}

data "vsphere_datastore" "ds" {
  name          = var.datastore
  datacenter_id = data.vsphere_datacenter.dc.id
}

data "vsphere_network" "net" {
  name          = var.network
  datacenter_id = data.vsphere_datacenter.dc.id
}

# Every content library VM template is backed by an inventory template of the
# same name. Cloning that one uses the SOAP API; the library deploy endpoint
# answered 403 with the same privileges.
data "vsphere_virtual_machine" "template" {
  for_each      = var.images
  name          = each.value
  datacenter_id = data.vsphere_datacenter.dc.id
}

locals {
  expires = timeadd(plantimestamp(), "${var.ttl_hours}h")
  pool_id = var.resource_pool == "" ? data.vsphere_compute_cluster.cluster.resource_pool_id : data.vsphere_resource_pool.pool[0].id
}

resource "vsphere_virtual_machine" "vm" {
  for_each = var.images

  # tmp- prefix and the folder mark these VMs as disposable; the janitor
  # deletes anything in the folder with this prefix once it is past its TTL
  name             = "${var.name_prefix}${var.run_id}-${each.key}"
  folder           = var.folder
  resource_pool_id = local.pool_id
  host_system_id   = one(data.vsphere_host.host[*].id)
  datastore_id     = data.vsphere_datastore.ds.id

  num_cpus  = var.cpus
  memory    = var.memory_mb
  guest_id  = data.vsphere_virtual_machine.template[each.key].guest_id
  firmware  = data.vsphere_virtual_machine.template[each.key].firmware
  scsi_type = data.vsphere_virtual_machine.template[each.key].scsi_type

  annotation = join("\n", [
    "TEMPORARY - onigirazu e2e test VM, deleted automatically.",
    "Run: ${var.run_url}",
    "Created: ${plantimestamp()}",
    "Safe to delete after: ${local.expires}",
  ])

  extra_config = {
    # Read once by the image's e2e-access unit on first boot: the test user's
    # key and the host name (no guest customization: it costs a reboot)
    "guestinfo.e2e_authorized_key" = var.public_key
    "guestinfo.e2e_hostname"       = "e2e-${each.key}"
    "guestinfo.e2e_template"       = each.value
  }

  network_interface {
    network_id   = data.vsphere_network.net.id
    adapter_type = "vmxnet3"
  }

  disk {
    label            = "disk0"
    size             = data.vsphere_virtual_machine.template[each.key].disks[0].size
    thin_provisioned = true
    eagerly_scrub    = false
  }

  clone {
    template_uuid = data.vsphere_virtual_machine.template[each.key].id
    # short-lived VMs: a delta disk on the base template's snapshot instead
    # of a full copy (e2e/image/build.sh makes it); a golden image (nightly
    # run) has no snapshot and is cloned in full
    linked_clone = startswith(each.value, "e2e-base-")
  }

  wait_for_guest_net_timeout = 10

  lifecycle {
    ignore_changes = [annotation]
  }
}

output "hosts" {
  value = { for k, vm in vsphere_virtual_machine.vm : k => vm.default_ip_address }
}
