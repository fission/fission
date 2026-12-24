# Local builder approval

`localbuilder` models two images and a tag that can change between validation and launch.
Only one image approves the custom wrapper.
The `host` fault accepts approval from the host.
The `tag` fault starts the current tag after checking a different image.
Both violate `ImageApproval`.
The model assumes immutable image IDs and groups the standard commands into one case.
Go tests cover the individual command strings.
