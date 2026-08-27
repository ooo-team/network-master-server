---
name: deploy-nms
description: Deploy the WsSignalingServer (the WebSocket signaling server for network-master-server / Zveronics' P2P mesh) to the nettop that runs it in production. Commits and pushes any pending local changes, then SSHes into the nettop to pull and rebuild the Docker container, then verifies the service actually came back up healthy. Use this whenever the user says "deploy NMS", "deploy the signaling server", "push this to the nettop", "restart the signaling server", or wants changes in network-master-server/WsSignalingServer live on the nettop.
---

# Deploy NMS (WsSignalingServer)

Ships local changes to `WsSignalingServer` and restarts the live container on the nettop. Two machines are involved — get both steps right or you'll restart the *old* code.

## Prerequisites / assumptions

- **Local repo**: `C:\Users\dimik\Work\network-master-server`
- **Nettop**: hostname `dimohazadiraserver`, MAC `7C:05:07:C7:E8:99`, user `dimoha_zadira`. **Its LAN IP drifts across reboots** (no DHCP reservation set as of 2026-08-19 — recommend setting one in the router's "Основные настройки" to stop this). Last confirmed IP: `192.168.1.69`. Don't trust a hardcoded IP here — before connecting, rediscover it from Windows with:
  ```powershell
  $ips = 1..254 | % { "192.168.1.$_" }
  ($ips | % { [System.Net.NetworkInformation.Ping]::new().SendPingAsync($_, 300) }) | Out-Null; Start-Sleep -Seconds 5
  arp -a | Select-String "7c-05-07-c7-e8-99"
  ```
  (Don't confuse it with `192.168.1.73`, MAC `00:E0:4C:68:11:A7` — a different device on the same LAN, "DMITRIY-TETERIN".) SSH host key fingerprint (same across all its IPs, since it's the same machine): `SHA256:hwivL5P0o7O5LgUuL+WzkiZFEieimEvXB1K859vojRs`.
- **Remote repo path**: assumed `~/network-master-server/WsSignalingServer` (mirrors the local layout). If that path doesn't exist on first connect, search for it (`find ~ -maxdepth 4 -iname WsSignalingServer -type d`) and once you find the real path, **update this file** so future runs don't have to search again.
- **Auth**: prefer the key at `C:\Users\dimik\.ssh\nms_deploy_ed25519` (`ssh -i ~/.ssh/nms_deploy_ed25519 dimoha_zadira@192.168.1.73`). If that key isn't yet installed in the nettop's `authorized_keys`, fall back to password auth via `plink` (`C:\Program Files\PuTTY\plink.exe -ssh -pw <password> ...`) — ask the user for the password in chat when needed, use it only for that one command, and never write it to any file (this skill, logs, or otherwise).
- **Known issue (as of 2026-08-16)**: SSH/TCP to `192.168.1.73` has been timing out even from the same wired LAN segment, despite the host answering ping — suspected router client-isolation or a nettop-side firewall dropping inbound TCP. If every connection attempt in step 2 times out, don't loop retrying — stop and tell the user connectivity is still broken rather than reporting a failed deploy as if it were a normal error.

## Steps

### 1. Commit and push local changes

```bash
cd "C:\Users\dimik\Work\network-master-server"
git status
```

If there are uncommitted changes under `WsSignalingServer/` (or anywhere in the repo — keep the commit scoped to what's actually changed):

```bash
git add -A
git commit -m "<describe what changed, based on the diff — don't just write 'update'>"
git push origin main
```

If `git status` is already clean and `origin/main` is up to date, skip straight to step 2 — don't create an empty commit.

### 2. Pull and rebuild on the nettop

SSH in (key first, password fallback per Prerequisites above) and run:

```bash
cd ~/network-master-server/WsSignalingServer   # or the discovered real path
git pull origin main
make deploy   # detects whether the container exists: builds+runs if new, build+restart (`update`) if it already exists
```

`make deploy` (see the `Makefile` in that directory) is the right target for almost every case — it's idempotent whether or not the container is currently running. Only reach for `make update` directly if you specifically know the container already exists and want to skip the existence check.

### 3. Verify the service is actually healthy

Still on the nettop:

```bash
make status                                    # docker ps filtered to signaling-server
docker logs --tail 50 signaling-server         # look for a clean startup, no crash loop
curl -sS -o /dev/null -w "%{http_code}\n" http://localhost:8080/   # or wscat/websocat against /ws if you want to confirm the actual WS upgrade
```

A restarted-but-crash-looping container (`docker ps` shows `Restarting`) is a failed deploy even though `make deploy` itself exits 0 — check `docker logs` before declaring success.

### 4. Report back

Tell the user, concisely:
- Whether anything was committed/pushed, and a one-line summary of what changed
- Whether the remote pull + rebuild succeeded
- Whether the container is confirmed healthy (from `docker ps` + logs), or what's wrong if not
- If step 2 never got a connection at all, say that plainly — that's a connectivity problem, not a deploy failure, and the two need different fixes
