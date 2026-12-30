# Chat benchmark (Linux, 2+ cores): messages are sent with POST and received over SSE or
# WebSocket; server on CPU0, load client on CPU1. Scenario: [server, mode, rooms, size, msgs/s, secs]
#   go build -o /tmp/chatsrv ./_bench/chat/server && go build -o /tmp/chatload ./_bench/chat/load
#   python3 _bench/chat/run.py '[["/tmp/chatsrv","sse",50,20,200,10],["/tmp/chatsrv","ws",50,20,200,10]]'
import json,subprocess,sys,time,urllib.request
B="http://127.0.0.1:9200"
def st(gc=0): return json.load(urllib.request.urlopen(f"{B}/stats?gc={gc}"))
def run(srvbin,mode,rooms,size,rate,secs=10):
    srv=subprocess.Popen(["taskset","-c","0",srvbin],stderr=subprocess.DEVNULL,env={"GOMAXPROCS":"1"})
    try:
        for _ in range(100):
            try: base=st(1); break
            except OSError: time.sleep(.05)
        cli=subprocess.Popen(["taskset","-c","1","/tmp/chatload","-mode",mode,"-rooms",str(rooms),"-size",str(size),"-rate",str(rate),"-secs",str(secs)],stdout=subprocess.PIPE,text=True)
        assert cli.stdout.readline().strip()=="READY"
        time.sleep(1); idle=st(1); time.sleep(3.5); c0=st()["cpu"]; t0=time.time()
        assert cli.stdout.readline().strip()=="SENT"
        s=st(); cpu=(s["cpu"]-c0)/(time.time()-t0)*100
        o=json.loads(cli.stdout.readline()); cli.wait()
        n=rooms*size
        o.update(mode=mode,rooms=rooms,size=size,users=n,rate=rate,cpu=round(cpu,1),kb_conn=round((idle["rss_mb"]-base["rss_mb"])*1024/n,1),rss_load=round(s["rss_mb"],1),bin=srvbin)
        return {k:(round(v,2) if isinstance(v,float) else v) for k,v in o.items()}
    finally: srv.terminate(); srv.wait()
if __name__=="__main__":
    for a in json.loads(sys.argv[1]): print(json.dumps(run(*a)),flush=True)
