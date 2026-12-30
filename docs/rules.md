# Desktop receive rules

Use a rule to give one paired Tailscale device limited permission to send files to this profile's private inbox. Choose a stable ID from `tailshare peers`. Check the device's fingerprint before pairing. The CLI never pairs a device on your behalf.

```sh
tailshare rules create --peer PHONE_ID --kind image --max-bytes 10485760 --ttl 15m --accept
tailshare rules list
tailshare rules run RULE_ID
tailshare rules remove RULE_ID
```

Copy the `id` from the create result. Keep the JSON private because it contains device IDs and fingerprints. Creating a rule saves consent without starting a listener. Run waits in the foreground for one matching object. Close any other TailShare receiver using the same profile first.

- Choose exactly one kind, `file` or `image`. A declared image can contain arbitrary bytes. TailShare never opens the result or puts it on the clipboard.
- Set a per-object limit from 1 byte to 1 TiB. The inbox quota still applies. The TTL starts at creation and must be positive and at most 24 hours. It also limits the transfer and receipt wait.
- One use is the default. Set `--count 3` at creation to allow three uses, running the same ID separately for each. The maximum is 100. A matching offer spends a use immediately before acceptance, even if the transfer later fails. Unmatched offers spend nothing. The last use removes the rule.
- The active Tailscale profile, local identity, peer ID and pinned key must match. A change of key requires a new rule. Expired entries remain visible until removed.
- Removing a rule prevents a waiting listener from spending another use. Stop that listener with Ctrl+C to release the port. Removal cannot recall a use already spent or stop an accepted transfer. Inspect received files and partials separately.
