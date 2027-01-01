# Threat model

Ferry carries user traffic and holds credentials for two production databases.

| Threat | Protection | What remains |
|---|---|---|
| Someone starts or approves a move without the right | Sign-in, roles per project, two people for the switch | Two people working together; a project admin can add members |
| Ferry is used to reach internal addresses | `FERRY_UPSTREAM_ALLOW`; link-local addresses, where cloud metadata lives, are refused when connecting | An allowlist that is too wide |
| A stolen token | Stored only as a hash, expires, can be revoked, limited to one project and role | Use until it's revoked |
| Database passwords leak | Only the worker has them. The database, API and logs hold only their names | Access to the worker's pod or secret |
| Another site submits forms for a signed-in person | Cross-origin requests are refused; cookies are `HttpOnly`, `SameSite` and, over HTTPS, `Secure` | |
| Script injection in the dashboard | Escaped templates and a content security policy | |
| History is changed to hide something | The history table refuses updates and deletes | A database owner; send logs to separate storage |
| Forged client addresses | Forwarding headers count only from `FERRY_TRUSTED_PROXIES` | |
| A changed image or dependency | Pinned CI actions, signed images checked before deploying, scans | A compromise of the build service |
| Private data in Ferry | Comparisons store field names, not values. No bodies in logs | `FERRY_RECORD_FILE` **does** store request bodies: use it briefly and delete the file |
| Traffic is read on the network | TLS in the proxy (`FERRY_TLS_CERT_PATH`) or in front of it | Traffic inside the cluster is plain HTTP unless you add a service mesh |
| The converter runs code it doesn't trust | Containers without internet, host folders or privileges, and limits on memory and processes. Dependencies are downloaded before that code is there | Containers share the computer's kernel: for hostile code, use a separate machine |
| Recorded requests hold personal data | `ferry convert` never prints their values and stores them readable only by you | An assistant with a shell could read the files |
| Kept requests hold personal data | The proxy sends the route and never the path, a header or a body, and the control plane refuses routes that the migration doesn't have | Names of fields that differ |
| The Code tab shows source code to people who shouldn't read it | Only members of the project, and only if an operator saved it. Lines that may hold a secret are left out | The secret scanner can miss one |

Not covered: an attacker who already controls the cluster or either database.
