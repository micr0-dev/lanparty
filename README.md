# LanParty

Dead-simple virtual LANs for playing old games with friends.

No accounts. No configuration. Just `host` and `join`.

## Usage

**Host a room:**

```bash
sudo ./lanparty host --server your-server.com
```

**Join a room:**

```bash
sudo ./lanparty join COOL-PANDA-42 --server your-server.com
```

## What you'll see

```
Connecting...

=========================================
  Room:    COOL-PANDA-42
  Your IP: 10.42.0.1
=========================================

Share the room code with friends!
Press Enter to see peers, Ctrl+C to leave.

Ready!

+ 10.42.0.2 joined
* 10.42.0.2 direct
```

Press **Enter** anytime to see the peer list with ping:

```
Peers:
  10.42.0.2  23ms  direct
  10.42.0.3  87ms  relay
```

Ping colors: green (<50ms) → yellow (<100ms) → orange (<150ms) → red (150ms+)

## Features

- **Auto P2P** - Tries direct connection via UDP hole punching
- **Auto fallback** - Uses relay if P2P fails (strict NAT, etc)
- **Auto reconnect** - Reconnects if connection drops
- **Ping display** - Color-coded latency for each peer

## Server

Run on any VPS:

```bash
./lanparty-relay
```

Opens TCP :7777 and UDP :7778.

## Building

```bash
go build -o lanparty ./cmd/lanparty
go build -o lanparty-relay ./cmd/lanparty-relay

# Windows
GOOS=windows go build -o lanparty.exe ./cmd/lanparty
```

## Windows

Download [wintun.dll](https://www.wintun.net/) and put it next to `lanparty.exe`. Run as Administrator.

## License

AGPL-3.0 - See [LICENSE](LICENSE)
