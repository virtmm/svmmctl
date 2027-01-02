# svmmctl

A command line client for SVMM, the Simple Virtual Machine Manager.

`svmmctl` connects to an SVMM server and does what you can do in the web interface, through the
server's REST API (`/api/v1`). It does not talk to the hypervisors or the agents itself, and it keeps
no state of its own: everything it shows and changes lives on the server. Anything the API can do,
`svmmctl` can do: clusters, hosts, VMs and their power state, disks, interfaces, snapshots, storage
pools and volumes, networks, commands and their results, users and tokens, the audit log.

The only thing left out is what the API leaves out: the graphical and serial consoles.

> **Status: early (version 0.10.0).** `whoami`, `api`, `clusters`, `hosts`, `vms`, `vm show`, the power actions, `command`, `user password`,
> the workload commands (`get`, `diff`, `apply`, `delete`) and `gitops pull` / `status` work; the others follow. The workload
> commands need server 0.10.0 or later (the Workloads API); the rest works with 0.9.x servers too. This page says what `svmmctl` is meant to be, so that the next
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
the machine: `SVMM_TOKEN_FILE` names a file that holds the token. `svmmctl` warns on stderr (and goes on) when that file is readable by group or other: `chmod 600` it. A server with a certificate from a
private CA is trusted with a CA file (`SVMM_CA`, PEM), not by turning verification off. Only `https://`
servers are accepted, and redirects are never followed, so the token cannot be sent anywhere else.

When the administrator password is lost and no administrator token is left, run `sudo svmm-reset-password`
on the primary server (server releases after 0.10.0).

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
svmmctl user password ann < FILE     # a new password for a user, one line on stdin; needs an administrator token
svmmctl api GET /vms                 # any API call: method, path and, when it takes one, a JSON body
svmmctl get workloads                # the workloads: id, name, phase, host, lifecycle, manager
svmmctl get workload ID              # one workload in JSON
svmmctl diff -f DIR                  # what apply would change (exit 4 when it would change something)
svmmctl apply [-prune] [-force] [-manager NAME] -f DIR
svmmctl delete [-force] [-manager NAME] -f FILE   # or: svmmctl delete workload ID
```

### Workloads from files

A workload is one YAML file (`.yaml` or `.yml`, any case); a directory of them, walked recursively, is the
desired state; a symlink to a directory inside it, or to a target that cannot be read, is an error, never skipped, and so is a workload file that is a symlink (exit 5). `id` (a lower-case uuid) names the workload; every other key is the spec, sent as
written: the VM fields of `POST /vms` (`name` is required) plus `placement`, `lifecycle`, `failover`,
`restart_grace`, `power`, `orphan` and `cloud_init`. Any other key is an error, and so is a
text value that YAML reads as something else (`name: 123`, `true`, a date): put it in quotes.

```yaml
id: 7c9e6679-7425-40de-944b-e07fc1f90ae7
name: web
memory_mib: 2048
vcpus: 2
placement:
  pinned: HOST_UUID
lifecycle: libvirt-autostart
power: running
```

Every file is checked before any request: one bad file or a duplicate `id` stops the run. `apply`
creates what is missing, replaces what differs (with the generation it just read, so it never
overwrites a change it has not seen) and leaves the rest. Each workload belongs to a manager
(`-manager`, default `svmmctl` except with `-prune`): a workload of another manager is refused unless `-force`, and the
workloads of this manager that have no file are reported as orphans and deleted only with `-prune`, and only when every file was applied: after a
failure or a refusal the run deletes nothing.
`-prune` needs an explicit `-manager`, one name per directory: every directory applied with the
default `svmmctl` shares it, so a prune of one directory would delete the workloads of the others.
Orphans only exist when `-f` names a directory: a single file is not the whole desired state, so
`-prune` with a file is a usage error. Under a directory with a `gitops.yaml` (`repo_id: NAME`),
found in the directory of `-f` or in a parent up to the one that holds `.git`, the manager is `gitops:NAME` and `apply`
refuses: `diff` works there, and `svmmctl gitops pull` applies it. A `gitops.yaml` in a directory below the one of `-f` is an
error (exit 5): run `diff` on that directory itself.

A prune with no workload file at all (a wrong path, a commit that moved the files) is refused with exit 5
and deletes nothing, in `apply -prune` and in `gitops pull`.
`delete` deletes only a workload of `-manager` (default `svmmctl`), or another manager's with `-force`;
`delete -f` refuses a file in a gitops repository: remove the file from the repository instead.

With `-o json`, `diff`, `apply` and `delete` print one JSON object per run instead of lines:
`{"results":[{"id","name","action","reason"}],"exit":N}`, where `exit` is the exit status of the run
(`reason` is left out when empty; failures and refusals are in `results` too, and still on stderr).
One that is about the whole run, such as a bad file or a gitops repository, has an empty `id` and
`name`. Exit statuses 2 and 3 print no object.

The exit statuses are in the table below: 4 when `diff` found changes, 5 when something was refused (a bad
file, another manager, a gitops repository, or 409, 412, 422 from the server).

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
| 4 | `diff` found changes |
| 5 | refused: a bad file, another manager's workload, a gitops repository, or `409`, `412`, `422` |

The reference of what the API offers is `docs/rest_api.yaml` in the
SVMM repository; the wiki page *REST API* has examples with `curl`.

## GitOps

`svmmctl gitops pull` keeps a git branch applied to SVMM. A repository (or a directory of it, named
by `-path`) holds workload files and, at its root, a `gitops.yaml`:

```
vms/
  gitops.yaml      repo_id: lab
  web.yaml
  db/postgres.yaml
```

`repo_id` (`[a-z0-9-]+`) names the manager: `gitops:lab`. The puller is told the same name with
`-repo-id` and refuses a round whose `gitops.yaml` names another, so a commit cannot point the prune
at the workloads of another repository. Each round fetches the branch into a
disposable checkout and applies the directory as `apply -prune` would, so a file removed from git
deletes its workload; workloads of other managers are left alone. A missing or bad `gitops.yaml`
refuses the round, and so does a submodule in that directory: its files are not in the checkout.
Two workload files whose names differ only in case stop it as well: some disks keep only one of them.
A `gitops.yaml` below that directory stops the round too: its workloads belong to another repository.

```
svmmctl gitops pull -repo https://git.example.com/infra/vms.git -repo-id lab -branch main -path vms -once
svmmctl gitops status
```

Without `-once` a round runs every `-interval` (default `1m`) until SIGINT or SIGTERM, which
also stop a round in flight (it is recorded as failed, `-once` exits 1, and the next start finishes the
work). The state directory (`-state`, default `$XDG_STATE_HOME/svmmctl/gitops`) holds `checkout`,
which each round resets and cleans, `checkout.owner`, which says that the puller made it (a `checkout`
without it is refused with exit 5 and left alone), a lock (one puller
per state directory: a second one exits 5) and `status.json`, the last round, which
`svmmctl gitops status` prints without a server or a token. Git runs as the `git` binary, with the
credentials it already knows, and only over `https` or `ssh` (`GIT_ALLOW_PROTOCOL=https:ssh`: no `file:` path, no `git://`, no `ext::` helper); user and password in `-repo` are left out of output and status.

[`contrib/svmmctl-gitops.service`](contrib/svmmctl-gitops.service) is an example systemd unit. Give
it the token of a service account made for gitops, in `SVMM_TOKEN_FILE`, not a person's token:
everything it writes is then attributed to the repository.

## Demo without a server

`svmm-fakeapi` serves the Workloads API in memory over HTTPS, so `get`, `diff`, `apply` and
`gitops pull` can be shown before an SVMM server has `/workloads`. Its reconciler only pretends: a
workload is `running` (or `stopped` when `power: stopped`) on its pinned host, and no VM is made.
Nothing is kept after it stops (Ctrl-C).

```sh
go build -o . ./cmd/...
openssl rand -hex 16 > /tmp/svmm-token
./svmm-fakeapi -token-file /tmp/svmm-token -ca-out /tmp/svmm-ca.pem &   # listens on 127.0.0.1:4443
export SVMM_SERVER=https://localhost:4443 SVMM_TOKEN_FILE=/tmp/svmm-token SVMM_CA=/tmp/svmm-ca.pem
./svmmctl apply -f internal/fakeapi/testdata/
./svmmctl get workloads
```

It makes a new self-signed certificate (for `localhost`, `127.0.0.1` and the host of `-listen`) at each
start and writes it to `-ca-out`. The token is read from `-token-file`, never from the command line.

## Building

`svmmctl` is a Go program that uses the standard library and one YAML module
(`go.yaml.in/yaml/v3`), so building it needs Go and nothing else (no libvirt headers, unlike the agent).

## License

Apache-2.0, see [LICENSE](LICENSE).
