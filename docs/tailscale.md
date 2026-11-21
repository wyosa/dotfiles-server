# Tailscale

```bash
bash scripts/services/tailscale.sh
```

Installs Tailscale from its repository and joins the tailnet: with
`TS_AUTHKEY`, or by opening the printed URL. UDP 41641 is opened in UFW for
direct connections.

## SSH only through the tailnet

`TS_SSH_ONLY=1` removes every public SSH rule from UFW and allows SSH only
on `tailscale0`. To avoid a lockout it refuses unless UFW is active and the
current session already comes through Tailscale — reconnect with
`ssh user@<tailscale ip>` and run the step again.

Disable key expiry for the machine in the Tailscale admin console:
otherwise SSH closes when the node key expires (the provider's console
still works).

Running the step again offers to re-open public SSH (`TS_SSH_PUBLIC=1`),
rate-limited as before.
