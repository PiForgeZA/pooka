package guest

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/PiForgeZA/pooka/internal/backend"
)

// Exec runs a command inside one environment. It is Backend.Exec without the
// environment name. The scripts in this package run as root.
type Exec func(ctx context.Context, cmd []string, opts backend.ExecOptions) (int, error)

// Script exit codes that carry a meaning.
const (
	exitInvalid  = 3 // a request the guest refuses: a missing dependency
	exitNotFound = 4 // no such service
)

// showProps are the systemctl show properties the state parser reads.
const showProps = "Id,ActiveState,SubState,MainPID,ExecMainStartTimestamp,ExecMainStatus,Result,NRestarts"

// listScript prints every definition, then one systemctl show block per unit.
const listScript = `cd ` + ServicesDir + ` 2>/dev/null || exit 0
set -- *.json
[ -e "$1" ] || exit 0
units=""
for f in "$@"; do echo "@@json $f"; cat "$f"; echo; units="$units pooka-${f%.json}.service"; done
echo "@@show"
systemctl show --timestamp=utc -p ` + showProps + ` $units`

// putScript writes the definition and the unit, enables and (re)starts the
// unit, waits until it settles or the wait runs out, then prints its state. A
// unit is active as soon as systemd forks it, before the command can fail, so
// the loop wants three active polls in a row (0.5 s) before it reports running.
// $1 name, $2 json, $3 unit, $4 wait in seconds, then the needs.
const putScript = `set -e
n=$1; json=$2; unit=$3; wait=$4; shift 4
for need in "$@"; do
  [ -e "` + ServicesDir + `/$need.json" ] || { echo "service $n needs $need, which does not exist" >&2; exit ` + "3" + `; }
done
mkdir -p ` + ServicesDir + `
printf '%s\n' "$json" >"` + ServicesDir + `/$n.json.tmp"
mv "` + ServicesDir + `/$n.json.tmp" "` + ServicesDir + `/$n.json"
printf '%s' "$unit" >"` + UnitDir + `/pooka-$n.service"
systemctl daemon-reload
systemctl enable "pooka-$n.service" >/dev/null
systemctl restart "pooka-$n.service"
i=0; up=0
while [ "$i" -lt $((wait*4)) ]; do
  st=$(systemctl show -p ActiveState,SubState --value "pooka-$n.service" | tr '\n' ' ')
  case "$st" in
    "failed "*|*auto-restart*) break;;
    "active "*) up=$((up+1)); [ "$up" -ge 3 ] && break;;
    *) up=0;;
  esac
  sleep 0.25; i=$((i+1))
done
systemctl show --timestamp=utc -p ` + showProps + ` "pooka-$n.service"`

// deleteScript stops, disables and removes a service. $1 name.
const deleteScript = `set -e
n=$1
[ -e "` + ServicesDir + `/$n.json" ] || { echo "service $n not found" >&2; exit 4; }
systemctl disable --now "pooka-$n.service" >/dev/null 2>&1 || true
rm -f "` + UnitDir + `/pooka-$n.service" "` + ServicesDir + `/$n.json"
systemctl daemon-reload
systemctl reset-failed "pooka-$n.service" >/dev/null 2>&1 || true`

// controlScript runs one systemctl action and prints the definition and the
// state in the listScript format. $1 name, $2 action, $3 signal.
const controlScript = `set -e
n=$1; a=$2; sig=$3
[ -e "` + ServicesDir + `/$n.json" ] || { echo "service $n not found" >&2; exit 4; }
case "$a" in
  signal) systemctl kill -s "$sig" "pooka-$n.service" ;;
  *) systemctl "$a" "pooka-$n.service" ;;
esac
echo "@@json $n.json"; cat "` + ServicesDir + `/$n.json"; echo
echo "@@show"
systemctl show --timestamp=utc -p ` + showProps + ` "pooka-$n.service"`

// run executes a script as root with positional arguments and returns stdout.
// Script exit codes map to backend errors; any other failure carries stderr.
func run(ctx context.Context, exec Exec, script string, args ...string) (string, error) {
	var out, errb bytes.Buffer
	cmd := append([]string{"sh", "-c", script, "pooka-services"}, args...)
	code, err := exec(ctx, cmd, backend.ExecOptions{Stdout: &out, Stderr: &errb, Root: true})
	if err != nil {
		return "", err
	}
	msg := strings.TrimSpace(errb.String())
	switch code {
	case 0:
		return out.String(), nil
	case exitInvalid:
		return "", backend.InvalidError(msg)
	case exitNotFound:
		return "", backend.NotFoundError(msg)
	default:
		if msg == "" {
			msg = strings.TrimSpace(out.String())
		}
		return "", fmt.Errorf("service command failed (exit %d): %s", code, msg)
	}
}

// Services lists the definitions in the environment with their state.
func Services(ctx context.Context, exec Exec) ([]backend.Service, error) {
	out, err := run(ctx, exec, listScript)
	if err != nil {
		return nil, err
	}
	return parseList(out)
}

// parseList reads the listScript output: "@@json <file>" blocks, then "@@show"
// and systemctl show blocks separated by blank lines.
func parseList(out string) ([]backend.Service, error) {
	specs := map[string]backend.ServiceSpec{}
	bad := map[string]string{} // definitions that do not parse, by name
	var order []string
	var cur strings.Builder
	curName := ""
	flush := func() error {
		if curName == "" {
			return nil
		}
		var s backend.ServiceSpec
		if err := json.Unmarshal([]byte(cur.String()), &s); err != nil {
			// One bad file must not hide the other services or block its own
			// delete. Report it as failed.
			bad[curName] = "bad definition in " + ServicesDir + "/" + curName + ".json: " + err.Error()
		}
		s.Name = curName
		specs[curName] = s
		order = append(order, curName)
		cur.Reset()
		curName = ""
		return nil
	}
	lines := strings.Split(out, "\n")
	i := 0
	for ; i < len(lines); i++ {
		l := lines[i]
		if l == "@@show" {
			if err := flush(); err != nil {
				return nil, err
			}
			i++
			break
		}
		if f, ok := strings.CutPrefix(l, "@@json "); ok {
			if err := flush(); err != nil {
				return nil, err
			}
			curName = strings.TrimSuffix(f, ".json")
			continue
		}
		cur.WriteString(l)
	}
	if err := flush(); err != nil {
		return nil, err
	}
	states := map[string]backend.ServiceState{}
	for _, block := range strings.Split(strings.Join(lines[min(i, len(lines)):], "\n"), "\n\n") {
		if strings.TrimSpace(block) == "" {
			continue
		}
		name, st := parseShow(block)
		states[name] = st
	}
	out2 := make([]backend.Service, 0, len(order))
	for _, n := range order {
		s := backend.Service{ServiceSpec: normalize(specs[n])}
		if st, ok := states[n]; ok {
			s.State = st
		} else {
			s.State = backend.ServiceState{Status: "stopped"}
		}
		if msg, ok := bad[n]; ok {
			s.State = backend.ServiceState{Status: "failed", Error: msg}
		}
		out2 = append(out2, s)
	}
	return out2, nil
}

// normalize makes nil slices empty so JSON renders [] as the Sprites schema wants.
func normalize(s backend.ServiceSpec) backend.ServiceSpec {
	if s.Args == nil {
		s.Args = []string{}
	}
	if s.Needs == nil {
		s.Needs = []string{}
	}
	return s
}

// parseShow reads one systemctl show block and maps it to a state (SPEC 19.1
// table). The name comes from Id.
func parseShow(block string) (string, backend.ServiceState) {
	kv := map[string]string{}
	for _, l := range strings.Split(block, "\n") {
		if k, v, ok := strings.Cut(l, "="); ok {
			kv[k] = strings.TrimSpace(v)
		}
	}
	name := strings.TrimSuffix(strings.TrimPrefix(kv["Id"], "pooka-"), ".service")
	st := backend.ServiceState{}
	st.PID, _ = strconv.Atoi(kv["MainPID"])
	st.ExitCode, _ = strconv.Atoi(kv["ExecMainStatus"])
	restarts, _ := strconv.Atoi(kv["NRestarts"])
	if t, err := time.Parse("Mon 2006-01-02 15:04:05 MST", kv["ExecMainStartTimestamp"]); err == nil {
		st.StartedAt = t
	}
	switch kv["ActiveState"] {
	case "active":
		st.Status = "running"
	case "activating", "reloading":
		st.Status = "starting"
		if kv["SubState"] == "auto-restart" {
			// Restart=always never reaches "failed"; a command that keeps
			// exiting cycles through auto-restart. Report that as failed.
			st.Status = "failed"
			st.Error = fmt.Sprintf("%s (status %d), restarted %d times", kv["Result"], st.ExitCode, restarts)
		}
	case "deactivating":
		st.Status = "stopping"
	case "failed":
		st.Status = "failed"
		st.Error = fmt.Sprintf("%s (status %d)", kv["Result"], st.ExitCode)
	default:
		st.Status = "stopped"
	}
	if st.Status != "running" {
		st.PID = 0
	}
	return name, st
}

// PutService validates and writes a definition, starts it and waits up to wait
// for it to settle. A second service with an http_port is refused with
// backend.ErrExists; a missing dependency with backend.ErrInvalid.
func PutService(ctx context.Context, exec Exec, spec backend.ServiceSpec, wait time.Duration) (backend.Service, error) {
	spec = normalize(spec)
	if err := backend.ValidateServiceSpec(spec); err != nil {
		return backend.Service{}, err
	}
	if spec.HTTPPort != 0 {
		existing, err := Services(ctx, exec)
		if err != nil {
			return backend.Service{}, err
		}
		for _, s := range existing {
			if s.HTTPPort != 0 && s.Name != spec.Name {
				return backend.Service{}, backend.ConflictError(fmt.Sprintf("another service already has an HTTP port configured (%s on %d)", s.Name, s.HTTPPort))
			}
		}
	}
	def, err := json.Marshal(spec)
	if err != nil {
		return backend.Service{}, err
	}
	if wait < 0 {
		wait = 0
	}
	args := append([]string{spec.Name, string(def), UnitFile(spec), strconv.Itoa(int(wait.Round(time.Second) / time.Second))}, spec.Needs...)
	out, err := run(ctx, exec, putScript, args...)
	if err != nil {
		return backend.Service{}, err
	}
	_, st := parseShow(out)
	return backend.Service{ServiceSpec: spec, State: st}, nil
}

// DeleteService stops and removes a service. It refuses with backend.ErrExists
// while another service needs it.
func DeleteService(ctx context.Context, exec Exec, svc string) error {
	if err := backend.ValidateName(svc); err != nil {
		return backend.InvalidError("service: " + err.Error())
	}
	existing, err := Services(ctx, exec)
	if err != nil {
		return err
	}
	var dependents []string
	for _, s := range existing {
		for _, n := range s.Needs {
			if n == svc {
				dependents = append(dependents, s.Name)
			}
		}
	}
	if len(dependents) > 0 {
		sort.Strings(dependents)
		return backend.ConflictError(fmt.Sprintf("service %s is needed by %s", svc, strings.Join(dependents, ", ")))
	}
	_, err = run(ctx, exec, deleteScript, svc)
	return err
}

// ControlService starts, stops, restarts or signals a service and returns its
// state afterwards.
func ControlService(ctx context.Context, exec Exec, svc string, a backend.ServiceAction) (backend.Service, error) {
	if err := backend.ValidateName(svc); err != nil {
		return backend.Service{}, backend.InvalidError("service: " + err.Error())
	}
	if err := backend.ValidateServiceAction(a); err != nil {
		return backend.Service{}, err
	}
	out, err := run(ctx, exec, controlScript, svc, a.Op, a.Signal)
	if err != nil {
		return backend.Service{}, err
	}
	svcs, err := parseList(out)
	if err != nil {
		return backend.Service{}, err
	}
	if len(svcs) != 1 {
		return backend.Service{}, fmt.Errorf("service %s: unexpected state output", svc)
	}
	return svcs[0], nil
}

// ServiceLogs streams journald lines of the unit through fn. With Follow it
// runs journalctl -f for that long; the timeout ends the command, which is
// the normal end, not an error.
func ServiceLogs(ctx context.Context, exec Exec, svc string, opts backend.LogOptions, fn func(backend.LogLine)) error {
	if err := backend.ValidateName(svc); err != nil {
		return backend.InvalidError("service: " + err.Error())
	}
	cmd := []string{"journalctl", "-u", UnitName(svc), "-o", "json", "--no-pager", "-q"}
	switch {
	case opts.SinceNow:
		cmd = append(cmd, "-n", "0")
	case opts.Lines > 0:
		cmd = append(cmd, "-n", strconv.Itoa(opts.Lines))
	default:
		cmd = append(cmd, "-n", "all")
	}
	follow := opts.Follow > 0
	if follow {
		cmd = append(cmd, "-f")
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, opts.Follow)
		defer cancel()
	}
	pr, pw := io.Pipe()
	var errb bytes.Buffer
	done := make(chan error, 1)
	go func() {
		code, err := exec(ctx, cmd, backend.ExecOptions{Stdout: pw, Stderr: &errb, Root: true})
		if err == nil && code != 0 && ctx.Err() == nil {
			err = fmt.Errorf("journalctl exited %d: %s", code, strings.TrimSpace(errb.String()))
		}
		pw.CloseWithError(err)
		done <- err
	}()
	sc := bufio.NewScanner(pr)
	sc.Buffer(make([]byte, 64<<10), 1<<20)
	for sc.Scan() {
		if l, ok := parseJournalLine(sc.Bytes()); ok {
			fn(l)
		}
	}
	// A line over the buffer stops the scanner before EOF; release the writer so
	// the exec can end.
	pr.CloseWithError(sc.Err())
	err := <-done
	if sc.Err() != nil {
		return fmt.Errorf("journal line too long: %w", sc.Err())
	}
	if ctx.Err() != nil {
		// The follow window ended, or the caller stopped reading. Both are a
		// normal end of the stream.
		return nil
	}
	return err
}

// parseJournalLine reads one `journalctl -o json` object. A MESSAGE that is not
// valid UTF-8 arrives as a byte array. PRIORITY 3 or lower is stderr.
func parseJournalLine(b []byte) (backend.LogLine, bool) {
	var raw struct {
		Message  json.RawMessage `json:"MESSAGE"`
		Priority string          `json:"PRIORITY"`
		Realtime string          `json:"__REALTIME_TIMESTAMP"`
	}
	if json.Unmarshal(b, &raw) != nil || len(raw.Message) == 0 {
		return backend.LogLine{}, false
	}
	var msg string
	if json.Unmarshal(raw.Message, &msg) != nil {
		var bs []byte
		if json.Unmarshal(raw.Message, &bs) != nil {
			return backend.LogLine{}, false
		}
		msg = string(bs)
	}
	l := backend.LogLine{Stream: "stdout", Data: msg + "\n"}
	if p, err := strconv.Atoi(raw.Priority); err == nil && p <= 3 {
		l.Stream = "stderr"
	}
	if us, err := strconv.ParseInt(raw.Realtime, 10, 64); err == nil {
		l.Time = time.UnixMicro(us).UTC()
	}
	return l, true
}
