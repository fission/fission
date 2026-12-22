# Webhook certificate upgrades

The `webhookcert` model lets two webhook replicas and the API server load a Helm upgrade in any order.
When the existing certificate qualifies for reuse, every replica must remain trusted throughout the upgrade.
The model covers incomplete metadata, renewal, DNS changes and explicit rotation as separate cases.
When rotation is necessary, it checks agreement after all three consumers reload.
It does not guarantee uninterrupted admission during rotation or model X.509 validation.
`TestWebhookCertificateUpgrade` checks the rendered certificate against every webhook configuration.
`TestWebhookCertificateSources` covers supplied certificates and cert-manager.

- `webhookcert-mint.cfg` rotates on every upgrade and violates `StableAdmission`.
- `webhookcert-expiry.cfg` ignores the renewal window and violates `ValidReuse`.
- `webhookcert-names.cfg` ignores changed DNS names and violates `CorrectHost`.
- `webhookcert-force.cfg` ignores an explicit rotation and violates `RotationHonored`.
- `webhookcert-split.cfg` generates an independent trust bundle and violates `EventualMatch`.
