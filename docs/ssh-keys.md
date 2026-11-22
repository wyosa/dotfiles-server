# SSH keys

Keys from the server to GitHub, GitLab, Gitea/Forgejo, Tangled or another
server — one key per purpose.

```bash
bash scripts/ssh-key.sh                                  # asks what the key is for
bash scripts/ssh-key.sh github
bash scripts/ssh-key.sh gitea --host git.example.com --port 2222
bash scripts/ssh-key.sh deploy-shop --host github.com    # a second GitHub key
bash scripts/ssh-key.sh backup --host 203.0.113.7        # a server
bash scripts/ssh-key.sh --list
```

- `~/.ssh/id_ed25519_<name>`; running it again for the same name shows and
  copies the same key
- the public key is copied to your clipboard (OSC 52 over SSH, also through
  tmux) with a link to the service's key page
- a `~/.ssh/config` block per key: the first key for a host answers to the
  real host name, so clone URLs from the website work; later keys get an
  alias
- GitHub host keys are pinned from `api.github.com/meta`
- after you add the key, `ssh -T` checks it

On a server prefer **deploy keys** (repository → Settings → Deploy keys,
write access off): if the server is taken over, an account key opens every
repository you can push to, a deploy key only one, read-only. Keys without a
passphrase are as safe as the server's disk.

The kind of service comes from the name (`gitea-work` → Gitea) or the host.
Self-hosted Gitea and Tangled knots usually listen on port 2222.
