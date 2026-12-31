# AI egress proxy resilience (Proton OpenVPN + microsocks)

Production AI traffic leaves through two operator-created containers that are
**not** in this repo's compose: `leksuu-openvpn` (Proton OpenVPN, TCP) and
`leksuu-socks` (microsocks). They are a single point of failure: tunnel drop,
blocked Proton server, or expired account session kills chat / writing /
pronunciation together. This doc is the operator runbook; nothing here is
applied automatically.

## 1. Auto-restart + healthcheck (apply to the live containers)

`restart: unless-stopped` cannot be added to a running container — recreate
them with it (or `docker update --restart unless-stopped leksuu-openvpn
leksuu-socks`, which works live). Healthchecks likewise need recreation;
the compose snippet below is the target shape to fold into the operator
script that creates them:

```yaml
services:
  openvpn:
    container_name: leksuu-openvpn
    image: <current-openvpn-image>        # keep whatever the operator script uses
    restart: unless-stopped
    cap_add: [NET_ADMIN]
    devices: ["/dev/net/tun"]
    # ... existing volumes/env (Proton .ovpn + credentials) unchanged ...
    healthcheck:
      # Healthy only if traffic really exits via the tunnel: the public IP
      # seen through it must NOT be the Iranian host's own IP. Replace
      # <HOST_PUBLIC_IP>. wget ships in most alpine-based images; if this
      # image lacks it, use the equivalent curl/python one-liner.
      test: ["CMD-SHELL", "wget -qO- --timeout=10 https://api.ipify.org | grep -qv '<HOST_PUBLIC_IP>'"]
      interval: 60s
      timeout: 15s
      retries: 3
      start_period: 60s
    logging: {driver: json-file, options: {max-size: "10m", max-file: "3"}}
    mem_limit: 256m
    cpus: 0.5

  socks:
    container_name: leksuu-socks
    image: <current-microsocks-image>
    restart: unless-stopped
    network_mode: "service:openvpn"       # as today: SOCKS exits via the tunnel
    depends_on:
      openvpn: {condition: service_healthy}
    healthcheck:
      # SOCKS port accepting + an end-to-end request through the proxy.
      # Adjust port (1080 assumed) and tool availability to the image.
      test: ["CMD-SHELL", "wget -qO- --timeout=10 https://api.ipify.org >/dev/null"]
      interval: 60s
      timeout: 15s
      retries: 3
      start_period: 30s
    logging: {driver: json-file, options: {max-size: "10m", max-file: "3"}}
    mem_limit: 128m
    cpus: 0.25
```

Notes:
- A healthcheck alone does not restart a container — Docker only marks it
  `unhealthy`. Pair it with one of: (a) a tiny host cron/systemd timer every
  5 min: `docker inspect -f '{{.State.Health.Status}}' leksuu-openvpn` →
  `docker restart` if unhealthy; or (b) an autoheal-style sidecar. (a) is
  enough here and adds no new moving part. Alert on repeated restarts
  (e.g. >3/hour) instead of restarting forever in silence.
- The IP-echo healthcheck itself goes through Proton; if Proton blocks the
  echo service, the check false-alarms. `api.ipify.org` is one option; any
  plain-text IP echo works. Test it once by hand inside the container.

## 2. Pick a closer Proton server (latency)

The tunnel currently lands far away (Canada in the audit), and TCP-over-TCP
amplifies every round trip. Operator steps:

1. In the Proton account, download OpenVPN configs for the **closest**
   locations that still reach the AI provider (try Netherlands / Germany
   first; verify the AI provider accepts traffic from that exit country —
   some providers geo-block certain exits).
2. Swap the `.ovpn` in the openvpn container, restart it, then verify:
   exit IP country, AI chat + pronunciation end-to-end, and rough latency
   (`time curl -x socks5h://127.0.0.1:<socks-port> https://api.openai.com/v1/models -H "Authorization: Bearer …"` or the app's own proxy test).
3. Keep the old config file on the host so reverting is a file swap + restart.
4. Prefer UDP configs if the host's network allows them (less head-of-line
   blocking than TCP); if UDP is blocked/filtered, stay on TCP — test, don't
   assume.

## 3. Fallback so one failure degrades, not breaks

- Configure the admin **Fallback provider** to a second route/model (a
  different provider or the same provider via a different egress) so a dead
  tunnel degrades AI quality instead of removing the feature.
- Keep a second, ready-to-use Proton config (different country/server) on the
  host; switching is then minutes, not a research project during an outage.
- Medium term (audit recommendation): a small foreign VPS as dedicated
  egress (WireGuard) removes dependence on a consumer VPN account, its
  session limits, and shared exit IPs. That is a purchase + migration
  decision for the operator, not done here.

## 4. When AI breaks: 2-minute triage

1. `docker ps` — are `leksuu-openvpn` / `leksuu-socks` up and `healthy`?
2. `docker logs --tail 50 leksuu-openvpn` — auth failure / TLS / reconnect loop?
3. Exit IP through the proxy (above) — Iranian IP means the tunnel is down
   and traffic may be leaking direct or failing; foreign IP means look at
   the provider/account instead.
4. Swap to the standby config (step 3) before deep debugging.
