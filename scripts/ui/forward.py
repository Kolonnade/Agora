#!/usr/bin/env python3
"""Relay TCP connections from LISTEN_HOST:PORT to TARGET_HOST:PORT.

Agora listens on loopback only, and its base URL must be a domain name
(WebAuthn), so a UI test uses http://localhost:PORT everywhere. For an iOS
Simulator inside a Tart VM, two relays make that work:

  host:  scripts/ui/forward.py 192.168.64.1 8097 127.0.0.1     (bridge -> Agora)
  guest: forward.py 127.0.0.1 8097 192.168.64.1                (localhost -> host)

Safari in the Simulator shares the VM's network, so its localhost is the
VM's. Standard library only: it runs in the VM as is.
"""
import asyncio, sys


async def pipe(r, w):
    try:
        while True:
            b = await r.read(65536)
            if not b:
                break
            w.write(b)
            await w.drain()
    except (ConnectionError, asyncio.CancelledError):
        pass
    finally:
        try:
            w.close()
        except Exception:
            pass


async def main(host, port, target):
    async def handle(cr, cw):
        try:
            ur, uw = await asyncio.open_connection(target, port)
        except OSError:
            cw.close()
            return
        await asyncio.gather(pipe(cr, uw), pipe(ur, cw))

    server = await asyncio.start_server(handle, host, port)
    print(f"forwarding {host}:{port} -> {target}:{port}", flush=True)
    async with server:
        await server.serve_forever()


if __name__ == "__main__":
    asyncio.run(main(sys.argv[1], int(sys.argv[2]), sys.argv[3] if len(sys.argv) > 3 else "127.0.0.1"))
