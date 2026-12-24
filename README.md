# svmmctl

A command line client for SVMM, the Simple Virtual Machine Manager.

`svmmctl` connects to an SVMM server and does what you can do in the web interface, through the
server's REST API (`/api/v1`). It does not talk to the hypervisors or the agents itself, and it keeps
no state of its own: everything it shows and changes lives on the server. Anything the API can do,
`svmmctl` can do: clusters, hosts, VMs and their power state, disks, interfaces, snapshots, storage
pools and volumes, networks, commands and their results, users and tokens, the audit log.

The only thing left out is what the API leaves out: the graphical and serial consoles.

> **Status: early (version 0.9.1, the server's version).** `whoami`, `api`, `clusters`, `hosts`, `vms`, `vm show`, the power actions and
> `command` work; the others follow. This page says what `svmmctl` is meant to be, so that the next
> commands follow it.

## Authentication

An API token, and nothing else. There is no user name and password login in `svmmctl`.

1. Create a token in the web interface (*API tokens*), or with `POST /api/v1/tokens`. A token never
   has more rights than the user who made it, and can be revoked at any time.
2. Give it to `svmmctl` together with the address of the server:

   ```sh
   export SVMM_SERVER=https://svmm.example.com:4443
   export SVMM_TOKEN=svmm_<id>_<secret>
   svmmctl vms
   ```

The token is sent as `Authorization: Bearer <token>` on every request. Prefer the environment variable
or a token file to a command line option: the arguments of a program are visible to the other users of
the machine: `SVMM_TOKEN_FILE` names a file that holds the token. A server with a certificate from a
private CA is trusted with a CA file (`SVMM_CA`, PEM), not by turning verification off. Only `https://`
servers are accepted, and redirects are never followed, so the token cannot be sent anywhere else.

## Using it

The commands follow the API: a noun for what you work on and a verb for what you do. The output is a
table for people, or the server's JSON for scripts.

```sh
svmmctl whoami                       # who the token is, its role and clusters
svmmctl clusters                     # the clusters you can see
svmmctl hosts                        # their hosts
svmmctl vms -state running          # VMs; filters -q TEXT, -cluster ID, -host UUID, -state STATE
svmmctl vm show web-1                # one VM in JSON; a VM is its name or AGENT_ID/UUID
svmmctl vm start -wait 2m web-1      # power actions: start, stop, force_stop, reboot, pause, resume
svmmctl command -wait 1m ID          # the state and the result of a command
svmmctl api GET /vms                 # any API call: method, path and, when it takes one, a JSON body
```

Most changes are asynchronous: the server answers `202` with a command, and the command's result comes
later. `svmmctl` prints the command and, when asked to, waits until it is `ok`, `error` or `timeout`.
A `403` is also what a token below the needed role gets: sharing a host directory with a VM and attaching a disk by path need an administrator token (server 0.9.1 and later), as raw XML does.
Errors from the server (`401`, `403`, `404`, `409`, `422`, `503`) are shown with the server's message
(for a `422`, also the fields it refused), and the exit status is not zero:

| Exit status | Meaning |
|---|---|
| 0 | done |
| 1 | the request failed, or the command ended in `error` or `timeout` |
| 2 | bad usage: unknown command, wrong arguments |
| 3 | the configuration cannot work: no `SVMM_SERVER`, not `https`, no token, an unreadable token or CA file |

The reference of what the API offers is `docs/rest_api.yaml` in the
SVMM workspace; the wiki page *REST API* has examples with `curl`.

## Building

`svmmctl` is a Go program that uses only the standard library, so building it needs Go and nothing
else (no libvirt headers, unlike the agent).

## License

Apache-2.0, see [LICENSE](LICENSE).
