package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

const (
	adminKey       = "bench-admin-key"
	prometheusLink = "docker.io/prom/prometheus:v3.16.0"
	startTimeout   = 30 * time.Second
	localhost      = "127.0.0.1"
	promName       = "prometheus"
	firstPort      = 20000
	nbPorts        = 12000
)

var shopServices = []string{"gateway", "catalog", "checkout", "new-checkout", "payment", "inventory"}

// Setup is what does not depend on the scenario.
type Setup struct {
	Dir        string // where the logs and the results are written
	Relay      string // binary of the relay proxy
	Prometheus string // binary of Prometheus
	Eval       string
	Traces     bool // the guard reads the traces instead of Prometheus
	Steps      string
	Step       time.Duration
	Baseline   time.Duration
	Polling    time.Duration
	BlindAfter time.Duration // 0 is the default of the relay proxy
	Max        time.Duration // longest release
	Seconds    float64       // scale of the onsets, 1 by default
	Relays     int           // relay proxies that run the guard
	Parallel   int
	// LabelDefault counts the users whose flag could not be evaluated with the old variation.
	LabelDefault bool
	Quiet        bool
}

func setupFlags(fs *flag.FlagSet) *Setup {
	s := &Setup{}
	fs.StringVar(&s.Dir, "out", filepath.Join(os.TempDir(), "guarded_rollout_shop"), "directory of the logs and results")
	fs.StringVar(&s.Relay, "relay", "", "binary of the relay proxy, built from this repository by default")
	fs.StringVar(&s.Prometheus, "prometheus", "", "binary of Prometheus, extracted from its docker image by default")
	fs.StringVar(&s.Eval, "eval", evalRelay, "who evaluates the flag: relay (OFREP) or inprocess (Go module)")
	fs.BoolVar(&s.Traces, "traces", false, "the guard reads the OpenTelemetry traces instead of Prometheus")
	fs.StringVar(&s.Steps, "steps", "5,25,50,100", "steps of the release")
	fs.DurationVar(&s.Step, "step", 20*time.Second, "duration of a step")
	fs.DurationVar(&s.Baseline, "baseline", 10*time.Second, "time watched before the first step")
	fs.DurationVar(&s.Polling, "polling", time.Second, "polling interval of the relay proxies")
	fs.DurationVar(&s.BlindAfter, "blind-after", 0, "blindAfter of the plan, the default of the relay proxy when 0")
	fs.DurationVar(&s.Max, "max", 210*time.Second, "longest time given to a release")
	fs.Float64Var(&s.Seconds, "onset-scale", 1, "multiplies the onsets of the scenarios")
	fs.IntVar(&s.Relays, "relays", 2, "relay proxies, each of them runs the guard")
	fs.IntVar(&s.Parallel, "parallel", 6, "releases at the same time")
	fs.BoolVar(&s.LabelDefault, "label-default", false,
		"the metrics count the users whose flag could not be evaluated with the old variation")
	fs.BoolVar(&s.Quiet, "quiet", false, "only print the aggregates")
	return s
}

// prepare finds or builds the binaries.
func (s *Setup) prepare(ctx context.Context) error {
	if err := os.MkdirAll(s.Dir, 0o750); err != nil {
		return err
	}
	if s.Relay == "" {
		root, err := exec.CommandContext(ctx, "go", "list", "-m", "-f", "{{.Dir}}").Output()
		if err != nil {
			return fmt.Errorf("run this command from the repository, or use -relay: %w", err)
		}
		s.Relay = filepath.Join(s.Dir, "relayproxy")
		build := exec.CommandContext(ctx, "go", "build", "-o", s.Relay, "./cmd/relayproxy") //nolint:gosec // our binary
		build.Dir = strings.TrimSpace(string(root))
		if out, err := build.CombinedOutput(); err != nil {
			return fmt.Errorf("could not build the relay proxy: %w\n%s", err, out)
		}
	}
	if s.Prometheus != "" {
		return nil
	}
	if path, err := exec.LookPath(promName); err == nil {
		s.Prometheus = path
		return nil
	}
	s.Prometheus = filepath.Join(s.Dir, promName)
	if _, err := os.Stat(s.Prometheus); err == nil {
		return nil
	}
	return extractPrometheus(ctx, s.Prometheus)
}

func extractPrometheus(ctx context.Context, to string) error {
	out, err := exec.CommandContext(ctx, "docker", "create", prometheusLink).Output()
	if err != nil {
		return fmt.Errorf("could not get Prometheus from docker, use -prometheus: %w", err)
	}
	id := strings.TrimSpace(string(out))
	defer func() { _ = exec.Command("docker", "rm", id).Run() }()                    //nolint:gosec,noctx // the id comes from docker
	return exec.CommandContext(ctx, "docker", "cp", id+":/bin/prometheus", to).Run() //nolint:gosec // our path
}

// process is a program that can be killed and started again.
type process struct {
	name string
	path string
	args []string
	cmd  *exec.Cmd
	done chan struct{}
}

// Stack is a shop, its Prometheus and its relay proxies.
type Stack struct {
	setup     Setup
	scenario  Scenario
	guarded   bool
	breakable bool // the relay proxies reach Prometheus through links that can be cut
	dir       string
	flagFile  string
	ports     map[string]int
	processes map[string]*process
	links     []*link
}

func relayName(i int) string { return fmt.Sprintf("relay%d", i) }

func newStack(setup Setup, name string, s Scenario, guarded bool) (*Stack, error) {
	dir := filepath.Join(setup.Dir, name)
	if err := os.RemoveAll(dir); err != nil {
		return nil, err
	}
	if err := os.MkdirAll(dir, 0o750); err != nil {
		return nil, err
	}
	return &Stack{setup: setup, scenario: s, guarded: guarded, dir: dir, flagFile: filepath.Join(dir, "flags.yaml"),
		processes: map[string]*process{}}, nil
}

func (s *Stack) relays() int {
	if s.guarded {
		return s.setup.Relays
	}
	return 1
}

func (s *Stack) url(name string) string { return fmt.Sprintf("http://%s:%d", localhost, s.ports[name]) }

// ports are given once. They are below the ones that the system gives to the outgoing connections.
var ports = struct {
	sync.Mutex
	next int
}{next: firstPort + os.Getpid()*101%nbPorts}

func freePort() (int, error) {
	ports.Lock()
	defer ports.Unlock()
	for range nbPorts {
		ports.next = firstPort + (ports.next-firstPort+1)%nbPorts
		l, err := net.Listen("tcp", fmt.Sprintf("%s:%d", localhost, ports.next)) //nolint:noctx // it returns at once
		if err == nil {
			return ports.next, l.Close()
		}
	}
	return 0, errors.New("no free port")
}

func (s *Stack) allocate() error {
	names := append([]string{promName}, shopServices...)
	for i := range s.relays() {
		names = append(names, relayName(i))
	}
	s.ports = map[string]int{}
	for _, name := range names {
		port, err := freePort()
		if err != nil {
			return err
		}
		s.ports[name] = port
	}
	return nil
}

func (s *Stack) start(name, path string, args ...string) error {
	p := &process{name: name, path: path, args: args}
	s.processes[name] = p
	return s.launch(p)
}

func (s *Stack) launch(p *process) error {
	out, err := os.OpenFile(filepath.Join(s.dir, p.name+".log"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	defer func() { _ = out.Close() }()
	p.cmd = exec.Command(p.path, p.args...) //nolint:gosec,noctx // our own programs, stopped by Stack.close
	p.cmd.Stdout, p.cmd.Stderr = out, out
	tie(p.cmd)
	if err := p.cmd.Start(); err != nil {
		return err
	}
	done := make(chan struct{})
	p.done = done
	cmd := p.cmd
	go func() {
		_ = cmd.Wait()
		close(done)
	}()
	return nil
}

func (s *Stack) restart(name string) error { return s.launch(s.processes[name]) }

func (s *Stack) signal(name string, signal syscall.Signal) {
	p := s.processes[name]
	_ = p.cmd.Process.Signal(signal)
	if signal == syscall.SIGKILL {
		<-p.done
	}
}

func (s *Stack) close() {
	for _, p := range s.processes {
		_ = p.cmd.Process.Signal(syscall.SIGCONT)
		_ = p.cmd.Process.Kill()
	}
	for _, l := range s.links {
		l.close()
	}
}

// up starts everything, and returns once the shop has traffic.
func (s *Stack) up(ctx context.Context) error {
	if err := s.allocate(); err != nil {
		return err
	}
	if err := s.writeFlags(plainFlag); err != nil {
		return err
	}
	if err := s.startRelays(); err != nil {
		return err
	}
	if s.guarded && !s.setup.Traces {
		if err := s.startPrometheus(); err != nil {
			return err
		}
	}
	for i := range s.relays() {
		if err := waitHTTP(ctx, s.url(relayName(i))+"/health"); err != nil {
			return err
		}
	}
	return s.startShop(ctx)
}

func (s *Stack) startRelays() error {
	for i := range s.relays() {
		name := relayName(i)
		conf := map[string]any{
			"server":          map[string]any{"mode": "http", "host": localhost, "port": s.ports[name]},
			"loglevel":        "info",
			"pollingInterval": s.setup.Polling.Milliseconds(),
			"retriever":       map[string]any{"kind": "file", "path": s.flagFile},
			"authorizedKeys":  map[string]any{"admin": []string{adminKey}},
		}
		if s.guarded {
			guard, err := s.guardConfig(i)
			if err != nil {
				return err
			}
			conf["guard"] = guard
		}
		path := filepath.Join(s.dir, name+".json")
		content, err := json.MarshalIndent(conf, "", "  ")
		if err != nil {
			return err
		}
		if err := os.WriteFile(path, content, 0o600); err != nil {
			return err
		}
		if err := s.start(name, s.setup.Relay, "--config", path); err != nil {
			return err
		}
	}
	return nil
}

func (s *Stack) guardConfig(relay int) (map[string]any, error) {
	var peers []string
	for i := range s.relays() {
		if i != relay {
			peers = append(peers, s.url(relayName(i)))
		}
	}
	guard := map[string]any{"enabled": true, "interval": "1s", "readInterval": "2s", "peers": peers,
		"peersApiKey": adminKey}
	if s.setup.Traces {
		guard["traces"] = map[string]any{"enabled": true}
		return guard, nil
	}
	url := s.url(promName)
	if s.breakable {
		l, err := newLink(fmt.Sprintf("%s:%d", localhost, s.ports[promName]))
		if err != nil {
			return nil, err
		}
		s.links = append(s.links, l)
		url = "http://" + l.addr()
	}
	guard["prometheus"] = map[string]any{"url": url}
	return guard, nil
}

func (s *Stack) startPrometheus() error {
	targets := make([]string, 0, len(s.ports))
	for _, name := range shopServices {
		targets = append(targets, strconv.Quote(fmt.Sprintf("%s:%d", localhost, s.ports[name])))
	}
	conf := fmt.Sprintf("global: {scrape_interval: 1s, scrape_timeout: 900ms}\nscrape_configs:\n"+
		"  - job_name: shop\n    static_configs: [{targets: [%s]}]\n", strings.Join(targets, ", "))
	path := filepath.Join(s.dir, "prometheus.yaml")
	if err := os.WriteFile(path, []byte(conf), 0o600); err != nil {
		return err
	}
	return s.start(promName, s.setup.Prometheus, "--config.file="+path,
		"--storage.tsdb.path="+filepath.Join(s.dir, "prometheus"), "--log.level=warn",
		fmt.Sprintf("--web.listen-address=%s:%d", localhost, s.ports[promName]))
}

func (s *Stack) startShop(ctx context.Context) error {
	self, err := os.Executable()
	if err != nil {
		return err
	}
	fault, err := json.Marshal(s.scenario)
	if err != nil {
		return err
	}
	relays := make([]string, 0, s.relays())
	traces := ""
	for i := range s.relays() {
		relays = append(relays, s.url(relayName(i)))
		if s.setup.Traces && s.guarded {
			traces += s.url(relayName(i)) + "/v1/traces,"
		}
	}
	checkout := []string{"checkout", "-inventory", s.url("inventory"), "-payment", s.url("payment")}
	services := map[string][]string{
		"catalog": {"catalog"}, "payment": {"payment"}, "inventory": {"inventory"},
		"checkout": checkout, "new-checkout": checkout,
		"gateway": {"gateway", "-catalog", s.url("catalog"), "-checkout", s.url("checkout"),
			"-new-checkout", s.url("new-checkout"), "-eval", s.setup.Eval, "-relays", strings.Join(relays, ","),
			"-flags", s.flagFile, "-fault", string(fault), "-truth", s.truthFile(),
			fmt.Sprintf("-label-default=%t", s.setup.LabelDefault)},
	}
	for name, args := range services {
		common := []string{"-addr", fmt.Sprintf("%s:%d", localhost, s.ports[name]), "-traces", traces}
		all := append([]string{args[0]}, append(common, args[1:]...)...)
		if err := s.start(name, self, all...); err != nil {
			return err
		}
	}
	for name := range services {
		if err := waitHTTP(ctx, s.url(name)+"/health"); err != nil {
			return err
		}
	}
	return s.start("load", self, "load", "-target", s.url("gateway"),
		"-rps", fmt.Sprint(s.scenario.RPS), "-swing", fmt.Sprint(s.scenario.Swing))
}

func (s *Stack) truthFile() string { return filepath.Join(s.dir, "truth.jsonl") }

func waitHTTP(ctx context.Context, url string) error {
	ctx, cancel := context.WithTimeout(ctx, startTimeout)
	defer cancel()
	for {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, http.NoBody)
		if err != nil {
			return err
		}
		if resp, err := client.Do(req); err == nil {
			drain(resp)
			if resp.StatusCode == http.StatusOK {
				return nil
			}
		}
		select {
		case <-ctx.Done():
			return errors.New(url + " did not start")
		case <-time.After(100 * time.Millisecond):
		}
	}
}

// injectFault breaks the new variation from now on.
func (s *Stack) injectFault(ctx context.Context, f Scenario) error {
	body, err := json.Marshal(f)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, s.url("gateway")+"/fault",
		strings.NewReader(string(body)))
	if err != nil {
		return err
	}
	resp, err := client.Do(req)
	if err == nil {
		drain(resp)
	}
	return err
}
