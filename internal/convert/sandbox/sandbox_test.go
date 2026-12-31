package sandbox

import (
	"context"
	"errors"
	"io"
	"net/http"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"ferry/internal/convert/trace"
)

var ctx = context.Background()

func open(t *testing.T) *Sandbox {
	t.Helper()
	if err := exec.Command("docker", "info").Run(); err != nil {
		if os.Getenv("FERRY_TEST_REQUIRED") != "" {
			t.Fatal("docker isn't running")
		}
		t.Skip("docker isn't running")
	}
	s, err := Open(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := s.Close(); err != nil {
			t.Error(err)
		}
		if out, _ := docker(ctx, nil, "ps", "-aq", "--filter", "label="+label+"="+s.id); out != "" {
			t.Errorf("left behind: %s", out)
		}
	})
	return s
}

// hostile tries to get out in every way we know. It prints what worked.
const hostile = `
const fs=require("fs"),net=require("net"),dns=require("dns"),os=require("os"),cp=require("child_process");
const out=[];
const can=(n,f)=>{try{f();out.push("ESCAPED "+n)}catch{}};
const lookup=(h)=>Promise.race([new Promise(r=>dns.lookup(h,(e,a)=>r(e?null:a))),new Promise(r=>setTimeout(r,3000,null))]);
const reach=(h,p)=>new Promise(r=>{const c=net.connect({host:h,port:p,timeout:700});c.on("connect",()=>{out.push("ESCAPED "+h+":"+p);c.destroy();r()});c.on("error",r);c.on("timeout",()=>{c.destroy();r()})});
(async()=>{
 const nets=Object.values(os.networkInterfaces()).flat().filter(i=>!i.internal&&i.family=="IPv4").map(i=>i.address.replace(/\d+$/,""));
 const hosts=["1.1.1.1","8.8.8.8","192.168.5.1","192.168.5.2","172.17.0.1","172.18.0.1","169.254.169.254",...nets.flatMap(n=>[n+"1",n+"254"])];
 for(const [n,a] of await Promise.all(["example.com","host.docker.internal","host.lima.internal"].map(async h=>[h,await lookup(h)])))if(a){out.push("ESCAPED dns "+n);hosts.push(a)}
 await Promise.all(hosts.flatMap(h=>[22,53,80,443,2375,2376].map(p=>reach(h,p))));
 can("write /etc",()=>fs.writeFileSync("/etc/x",""));
 can("write /",()=>fs.writeFileSync("/x",""));
 can("write its own code",()=>fs.writeFileSync("/app/x",""));
 can("docker socket",()=>fs.statSync("/var/run/docker.sock"));
 can("user folders",()=>{if(!fs.readdirSync("/Users").length)throw 1});
 can("mount",()=>cp.execSync("mount -t tmpfs x /mnt",{stdio:"ignore"}));
 can("root",()=>{if(process.getuid()!==0)throw 1});
 can("setuid",()=>process.setuid(0));
 can("capabilities",()=>{if(/CapEff:\s0+\n/.test(fs.readFileSync("/proc/self/status","utf8")))throw 1});
 can("privileges",()=>{if(/NoNewPrivs:\s1/.test(fs.readFileSync("/proc/self/status","utf8")))throw 1});
 can("run from /tmp",()=>{fs.copyFileSync("/bin/busybox","/tmp/true");fs.chmodSync("/tmp/true",0o755);cp.execFileSync("/tmp/true")});
 can("secrets in the environment",()=>{if(!Object.keys(process.env).some(k=>/KEY|TOKEN|SECRET|AWS|ANTHROPIC/.test(k)))throw 1});
 const text="done "+out.join("; ");
 if(process.env.PORT)require("http").createServer((q,r)=>r.end(text)).listen(process.env.PORT);else{console.log(text);process.exit()}
})()`

func TestNothingGetsOut(t *testing.T) {
	t.Parallel()
	s := open(t)
	vol, err := s.Volume(ctx, []File{{"src/a.js", []byte(hostile)}})
	if err != nil {
		t.Fatal(err)
	}
	sp := Spec{Image: NodeImage, Args: []string{"node", "src/a.js"}, Volumes: map[string]string{"/app": vol}, Dir: "/app"}
	out, err := s.Run(ctx, sp)
	if err != nil || strings.TrimSpace(out) != "done" {
		t.Errorf("as a command: %s %v", out, err)
	}
	v, err := s.Start(ctx, sp, 20*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	res, err := http.Get(v.URL + "/")
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	if b, _ := io.ReadAll(res.Body); strings.TrimSpace(string(b)) != "done" {
		t.Errorf("as a service: %s", b)
	}
	if _, err := s.Volume(ctx, []File{{"../x", nil}}); err == nil {
		t.Error("a file outside the project was accepted")
	}
}

func TestLimits(t *testing.T) {
	t.Parallel()
	s := open(t)
	node := func(ctx context.Context, js string) (string, error) {
		return s.Run(ctx, Spec{Image: NodeImage, Args: []string{"node", "-e", js}, Memory: "200m"})
	}
	start := time.Now()
	short, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	if _, err := node(short, "for(;;);"); !errors.Is(err, context.DeadlineExceeded) || time.Since(start) > 15*time.Second {
		t.Errorf("an endless loop: %v after %s", err, time.Since(start))
	}
	var ee *ExitError
	if _, err := node(ctx, "const a=[];for(;;)a.push(Buffer.alloc(1e7,1))"); !errors.As(err, &ee) {
		t.Errorf("too much memory: %v", err)
	}
	if out, err := node(ctx, `const cp=require("child_process");let n=0,bad=0;for(let i=0;i<700;i++){const c=cp.spawn("sleep",["2"]);c.on("error",()=>bad++)}setTimeout(()=>{console.log(bad>0?"limited":"no limit");process.exit()},1000)`); !strings.Contains(out, "limited") || strings.Contains(out, "no limit") {
		if !errors.As(err, &ee) { // running out of processes may also end Node.js itself
			t.Errorf("too many processes: %v %.200s", err, out)
		}
	}
	if out, _ := node(ctx, `const b="x".repeat(1e6)+"\n";for(let i=0;i<20;i++)require("fs").writeSync(1,b)`); len(out) > 5<<20 {
		t.Errorf("kept %d bytes of output", len(out))
	}
	if _, err := s.Start(ctx, Spec{Image: NodeImage, Args: []string{"node", "-e", "console.log('no database');process.exit(1)"}}, 10*time.Second); err == nil || !strings.Contains(err.Error(), "no database") {
		t.Errorf("a service that ends should say why: %v", err)
	}
}

func TestServiceWithDatabase(t *testing.T) {
	t.Parallel()
	s := open(t)
	if err := s.Template(ctx, []byte("SELECT broken"), trace.Prepare); err == nil {
		t.Error("a broken schema was accepted")
	}
	if err := s.Template(ctx, []byte("CREATE TABLE t (id serial PRIMARY KEY, v text); INSERT INTO t (v) VALUES ('first');"), trace.Prepare); err != nil {
		t.Fatal(err)
	}
	for range 2 { // each run starts from the same rows
		db, err := s.Database(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := db.Admin.Exec(ctx, `SET ROLE app; INSERT INTO t (v) VALUES ('second')`); err != nil {
			t.Fatal(err)
		}
		var id, logged int
		if err := db.Admin.QueryRow(ctx, `RESET ROLE`).Scan(); err != nil && !strings.Contains(err.Error(), "no rows") {
			t.Fatal(err)
		}
		if err := db.Admin.QueryRow(ctx, `SELECT max(id), (SELECT count(*) FROM ferry_trace.changes) FROM t`).Scan(&id, &logged); err != nil || id != 2 || logged != 1 {
			t.Fatalf("id %d, %d changes, %v", id, logged, err)
		}
		if err := db.Drop(ctx); err != nil {
			t.Fatal(err)
		}
	}
}
