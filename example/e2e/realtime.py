# Realtime end-to-end in a real browser (SSE or WebSocket, set by REALTIME on
# the server). Starts ./app itself so it can restart it mid-test.
#
#   npm run build && go build -o app .
#   python3 e2e/realtime.py sse
#   python3 e2e/realtime.py websocket
import os, subprocess, sys, threading, time
from http.server import BaseHTTPRequestHandler, HTTPServer
from playwright.sync_api import sync_playwright, expect

TRANSPORT = sys.argv[1] if len(sys.argv) > 1 else "sse"
B = "http://localhost:8080"
EVIL = "http://127.0.0.1:9998"  # another origin
env = dict(os.environ, APP_ENV="production", APP_KEY="e2e-key", REALTIME=TRANSPORT)

def start():
    p = subprocess.Popen(["./app"], env=env, stdout=open("/tmp/ginertia-rt.log", "a"), stderr=subprocess.STDOUT)
    for _ in range(50):
        try:
            import urllib.request; urllib.request.urlopen(B + "/login"); return p
        except Exception: time.sleep(0.1)
    raise SystemExit("app did not start")

class Evil(BaseHTTPRequestHandler):
    def do_GET(self):
        self.send_response(200); self.send_header("Content-Type", "text/html"); self.end_headers()
        self.wfile.write(b"<!doctype html><title>evil</title>")
    def log_message(self, *a): pass
evil = HTTPServer(("127.0.0.1", 9998), Evil)
threading.Thread(target=evil.serve_forever, daemon=True).start()

def ok(msg): print(f"✓ [{TRANSPORT}] {msg}", flush=True)

def login(ctx, email):
    pg = ctx.new_page()
    pg.goto(B + "/login")
    pg.get_by_label("Email").fill(email); pg.get_by_label("Password").fill("secret")
    pg.get_by_role("button", name="Log in").click(); expect(pg).to_have_url(B + "/")
    return pg

srv = start()
errors = []
try:
    with sync_playwright() as p:
        b = p.chromium.launch()
        ctx_a, ctx_b = b.new_context(), b.new_context()
        a = login(ctx_a, "alice@example.com")
        bb = login(ctx_b, "bob@example.com")
        a.on("pageerror", lambda e: errors.append(str(e)))
        reqs = []
        a.on("request", lambda r: r.headers.get("x-inertia") and reqs.append(r.headers.get("x-inertia-partial-data")))

        # --- A watches the Users page --------------------------------------
        a.goto(B + "/users")
        expect(a.locator(".live")).to_have_attribute("data-status", "open", timeout=5000)
        expect(a.locator(".stat b").first).to_have_text("20", timeout=5000)
        a.evaluate("window.__noReload = 1")
        ok("subscribed, status open")

        # --- B creates a user; A updates without navigating ------------------
        reqs.clear()
        bb.goto(B + "/users/create")
        bb.get_by_label("Name").fill("Realtime Rita"); bb.get_by_label("Email").fill("rita@example.com")
        bb.get_by_role("button", name="Create user").click()
        expect(bb.locator(".toast")).to_have_text("Created Realtime Rita.")  # flash still works
        expect(a.locator("tbody tr").first).to_contain_text("rita@example.com", timeout=5000)
        expect(a.locator(".live-msg")).to_contain_text("Realtime Rita was just added")
        expect(a.locator(".stat b").first).to_have_text("21", timeout=5000)
        assert a.evaluate("window.__noReload") == 1, "A did a full page load"
        partials = [r for r in reqs if r]
        # Inertia appends reset keys to "only", so compare as a set.
        assert len(partials) == 1, f"reloads not merged: {partials}"
        assert set(partials[0].split(",")) == {"users", "stats", "hasMore"}, partials
        rows = a.locator("tbody tr").count()
        ok(f"B creates user → A reloads users+stats in ONE partial request, no navigation ({rows} rows)")

        # --- B deletes it from its own Users page (live page + flash) ------
        bb.goto(B + "/users")
        expect(bb.locator(".live")).to_have_attribute("data-status", "open", timeout=5000)
        bb.on("dialog", lambda d: d.accept())
        bb.locator("tbody tr", has_text="rita@example.com").get_by_role("button", name="Delete").click()
        expect(bb.locator(".toast")).to_have_text("Deleted Realtime Rita.")
        expect(a.locator("tbody tr", has_text="rita@example.com")).to_have_count(0, timeout=5000)
        expect(a.locator(".stat b").first).to_have_text("20", timeout=5000)
        ok("delete propagates; flash toast survives with a live stream open")

        # --- Server restart: A reconnects and reloads -----------------------
        reqs.clear()
        srv.terminate(); srv.wait()
        expect(a.locator(".live")).not_to_have_attribute("data-status", "open", timeout=8000)
        srv = start()
        expect(a.locator(".live")).to_have_attribute("data-status", "open", timeout=20000)
        for _ in range(50):  # the client spreads this reload over 0-3s (reconnectJitter)
            if None in reqs: break
            a.wait_for_timeout(100)
        assert None in reqs, f"no full-props reload after reconnect: {reqs}"
        ok("server restart → reconnect → page props reloaded")

        # --- Security --------------------------------------------------------
        guest = b.new_context().new_page()
        guest.goto(B + "/login")
        st = guest.evaluate("fetch('/realtime/sse?channel=users', {headers:{Accept:'text/event-stream'}}).then(r => r.status)")
        assert st == 403, f"guest SSE status {st}"
        ws_guest = guest.evaluate("""() => new Promise((res) => {
            const ws = new WebSocket('ws://localhost:8080/realtime/ws')
            ws.onopen = () => ws.send(JSON.stringify({type: 'subscribe', channel: 'users'}))
            ws.onmessage = (m) => { res(JSON.parse(m.data)); ws.close() }
            ws.onerror = () => res('error')
        })""")
        assert ws_guest == {"type": "error", "channel": "users", "error": "forbidden"}, ws_guest
        ok("guest cannot subscribe (SSE 403, WebSocket 'forbidden')")

        # Cross-origin WebSocket from another site, with Alice's browser.
        ep = ctx_a.new_page(); ep.goto(EVIL + "/")
        cross = ep.evaluate("""() => new Promise((res) => {
            const ws = new WebSocket('ws://localhost:8080/realtime/ws')
            ws.onopen = () => res('opened')
            ws.onerror = () => res('rejected')
            setTimeout(() => res('timeout'), 3000)
        })""")
        same = a.evaluate("""() => new Promise((res) => {
            const ws = new WebSocket('ws://localhost:8080/realtime/ws')
            ws.onopen = () => { res('opened'); ws.close() }
            ws.onerror = () => res('rejected')
        })""")
        assert cross == "rejected" and same == "opened", (cross, same)
        ok("cross-origin WebSocket rejected, same-origin accepted")

        b.close()
finally:
    srv.terminate(); evil.shutdown()

if errors:
    print("PAGE ERRORS:", *errors, sep="\n  "); sys.exit(1)
print(f"\nREALTIME [{TRANSPORT}] ALL OK")
