# Orchestrates the realtime benchmark: server pinned to CPU0, load client to
# CPU1, fresh server per scenario. Prints one JSON line per scenario.
#   python3 _bench/realtime/run.py /path/rtsrv /path/rtload [counts...]
import json, subprocess, sys, time, urllib.request

SRV, LOAD = sys.argv[1], sys.argv[2]
COUNTS = [int(x) for x in sys.argv[3:]] or [200, 500, 2000]
B = "http://127.0.0.1:9100"

def stats(gc=False):
    return json.load(urllib.request.urlopen(B + "/stats" + ("?gc=1" if gc else "")))

def post(path):
    urllib.request.urlopen(urllib.request.Request(B + path, method="POST"))

def wait(pred, timeout=60):
    end = time.time() + timeout
    s = None
    while time.time() < end:
        try:
            s = stats()
        except OSError:
            time.sleep(0.1)
            continue
        if pred(s):
            return s
        time.sleep(0.2)
    raise SystemExit(f"timeout waiting, last stats {s}")

def scenario(mode, n, rate, secs, size=200):
    srv = subprocess.Popen(["taskset", "-c", "0", SRV, "-addr", ":9100"], stderr=subprocess.DEVNULL)
    try:
        wait(lambda s: True)
        base = stats(gc=True)
        cli = subprocess.Popen(["taskset", "-c", "1", LOAD, "-mode", mode, "-n", str(n), "-url", B,
                                "-d", f"{secs + 25}s"], stdout=subprocess.PIPE, stderr=subprocess.DEVNULL, text=True)
        wait(lambda s: s["conns"] >= n)
        time.sleep(2)
        idle = stats(gc=True)
        c0 = stats()["cpu_sec"]; time.sleep(5); idle_cpu = (stats()["cpu_sec"] - c0) / 5 * 100
        c0 = stats()["cpu_sec"]; t0 = time.time()
        post(f"/broadcast?rate={rate}&secs={secs}&size={size}")
        time.sleep(secs + 0.5)
        load = stats()
        busy_cpu = (load["cpu_sec"] - c0) / (time.time() - t0) * 100
        out = json.loads(cli.communicate()[0].strip().splitlines()[-1])
        after = wait(lambda s: s["conns"] == 0, 30)
        time.sleep(1)
        after = stats(gc=True)
        per_conn = (idle["rss_kb"] - base["rss_kb"]) / n
        expected = n * load["published"]
        return {
            "mode": mode, "ccu": n, "events_per_s": rate, "payload_b": size,
            "rss_base_mb": round(base["rss_kb"] / 1024, 1),
            "rss_idle_mb": round(idle["rss_kb"] / 1024, 1),
            "rss_load_mb": round(load["rss_kb"] / 1024, 1),
            "kb_per_conn": round(per_conn, 1),
            "heap_idle_mb": round(idle["heap_inuse"] / 2**20, 1),
            "stack_idle_mb": round(idle["stack"] / 2**20, 1),
            "goroutines_idle": idle["goroutines"], "goroutines_after": after["goroutines"],
            "cpu_idle_pct": round(idle_cpu, 1), "cpu_load_pct_of_1core": round(busy_cpu, 1),
            "delivered": out["received"], "expected": expected,
            "lat_p50_ms": out["p50_ms"], "lat_p99_ms": out["p99_ms"], "lat_max_ms": out["max_ms"],
            "failed": out["failed"],
        }
    finally:
        srv.terminate(); srv.wait()

for mode in ("sse", "ws"):
    for n in COUNTS:
        print(json.dumps(scenario(mode, n, rate=10, secs=15)), flush=True)
    print(json.dumps(scenario(mode, 500, rate=100, secs=10)), flush=True)
