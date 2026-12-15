# StorageSvc 
StorageSvc consists of 3 components
* Storage http request handler
* StowClient
* ArchivePruner

## StorageSvc  
This is the HTTP handler that serves requests to :
* upload archive into a storage
* fetch an archive from storage
* delete archive from storage

## StowClient 
This is the storage interface layer that interacts with stow package.
It provides methods to:
* write a file to storage
* retrieve a file from storage
* delete a file from storage
* get all files on storage

## ArchivePruner

The pruner runs every 60 minutes by default.
Set `storagesvc.archivePruner.interval` in minutes to change the interval.
It lists archives at least one minute old and then checks Package source and deployment URLs.
If a Package list fails, it skips deletion for that scan.

In static mode the pruner keeps scoped archives outside the configured namespaces.
Legacy archive IDs have no namespace, so include all namespaces that use them.
In dynamic and cluster modes, enabling the pruner grants the storage service permission to list Packages across all namespaces.
This includes tenants added after startup.

### S3 archive directory

Use a dedicated bucket or a separate `STORAGE_S3_SUB_DIR` for each installation.
Listing and cleanup select only lowercase UUIDv4 keys directly in that directory or under `_tenant_/<namespace>/`.
Other applications must keep objects with these names outside this directory.
Fission cannot distinguish them from its own archives.
A failed or cancelled listing discards all pages.
Cancellation cannot undo a delete that S3 has already accepted.
