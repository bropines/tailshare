# Offline relay in desktop tools

Use this experimental option when the recipient is offline. The Windows,
Linux and macOS tools include the Go client. The [Linux relay](../relay/README.md)
must be configured separately. Direct transfers never switch to it automatically.

## Before transferring

* Confirm the exact server origin with its operator, for example
  `https://relay.example:8443`. The client checks TLS using the system trust
  store and refuses redirects. Whichever origin you select receives the token.
* Obtain the correct token file through a confidential, authenticated channel.
  Senders need the deposit token. Recipients need the download token. Keep
  keys and tokens outside synced or shared folders.
* Use a private local directory that supports hard links. On Linux and macOS
  set permissions on private keys and tokens to `0600`. On Windows use NTFS.
  Your account must own these files. Only your account, SYSTEM and local
  administrators may have access. The client rejects unfamiliar ACL entries.

## Deliver one file

1. The recipient chooses **Create recipient key** in **Offline relay**.
   Back up the new `recipient.key` securely. Give the sender only the displayed
   `age1…` public key and verify the full key independently.
2. The sender chooses **Deposit encrypted file**, enters the HTTPS origin,
   selects the deposit token and a stable source file, and enters the verified
   public key. The client encrypts the contents with age X25519 while uploading.
   It computes the plaintext SHA-256 during that same read. The result shows
   the digest and a 32-character ID confirming storage. Only the encrypted
   contents go to the server.
3. Send the ID, expected filename and displayed SHA-256 to the recipient
   through a separate authenticated channel. Linux CLI users still receive
   only an ID and must calculate the source digest separately.
4. The recipient chooses **Receive encrypted file** and supplies the origin,
   download token, private key file, ID, sender's SHA-256 (64 hexadecimal
   characters), destination folder, new filename and plaintext size limit in
   MiB. Confirm the request. The desktop client verifies the decrypted bytes
   against that digest and discards the temporary file on mismatch.

The client checks the complete encrypted stream before publishing a new file.
Windows applies the desktop download marker to the temporary file first.
Existing files are preserved. A crash may leave hidden plaintext
`.tailshare-*` files in the chosen directory. Review and remove those manually.

Anyone with the public key can encrypt a replacement. Verify the sender and
digest separately. The server sees tokens, network addresses, IDs, timing and
approximate sizes. Downloads can repeat until expiry. There is no resume.
See [service limits and trust](../relay/README.md#limits-and-trust) for
retention, quota, replay and credential risks.
