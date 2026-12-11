package daemon

// Fork additions (Guimaraes-Davi/mcp-whatsapp), see FORK.md:
//
//   - allowedHostsMiddleware lets a reverse proxy in the same Docker network
//     reach the daemon by its service name (Host: whatsapp:8765).
//   - autoPair pairs from the log: with WHATSAPP_PAIR_PHONE it requests a
//     phone-number pairing code and prints it; otherwise, when enabled, it
//     prints the QR as text. Either way it starts a new pairing session
//     whenever the previous one expires, so a server whose /pair page sits
//     behind an OAuth proxy re-pairs without anyone opening it.

import (
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/mdp/qrterminal"

	"github.com/sealjay/mcp-whatsapp/internal/client"
	"github.com/sealjay/mcp-whatsapp/internal/forkcfg"
	"github.com/sealjay/mcp-whatsapp/internal/security"
)

// allowedHostsMiddleware maps a request whose Host is one of hosts (on the
// daemon's own port) to the loopback authority before the upstream
// authorityMiddleware checks it. It is only installed when bearer
// authentication is on, so every request it admits still needs the token.
func allowedHostsMiddleware(next http.Handler, hosts []string, port string) http.Handler {
	allowed := make(map[string]bool, len(hosts))
	for _, h := range hosts {
		allowed[strings.ToLower(h)] = true
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		host, p, err := net.SplitHostPort(r.Host)
		if err == nil && p == port && allowed[strings.ToLower(host)] {
			r.Host = net.JoinHostPort("127.0.0.1", port)
		}
		next.ServeHTTP(w, r)
	})
}

// pairObserver receives pairing-session events from pairFlow.
type pairObserver interface {
	qr(ctx context.Context, run *pairRun, code string)
	expired(ctx context.Context)
	paired()
	loggedOut()
}

// pairedAs is implemented by drivers that can report the paired account.
type pairedAs interface {
	PairedJID() string
}

const (
	// autoPairFastAttempts sessions are renewed right away (about 30 minutes
	// of codes); after that, one session every autoPairSlowDelay, so an
	// unattended server does not keep asking WhatsApp for codes.
	autoPairFastAttempts = 10
	autoPairFastDelay    = 5 * time.Second
	autoPairSlowDelay    = 15 * time.Minute
	// autoPairCodeTimeout bounds one pairing-code request.
	autoPairCodeTimeout = 30 * time.Second
	// autoPairCodeLifetime is what the log says about a code's validity: a
	// session lives about 160 s and the code is requested at its first QR.
	autoPairCodeLifetime = "cerca de 2 min"
)

type autoPair struct {
	flow   *pairFlow
	coder  pairCoder // nil when the driver cannot do phone pairing
	driver pairDriver
	phone  string
	out    io.Writer

	fastAttempts int
	fastDelay    time.Duration
	slowDelay    time.Duration
	after        func(time.Duration, func()) // time.AfterFunc, replaceable in tests

	mu       sync.Mutex
	attempts int
	lastRun  *pairRun
	timer    interface{ Stop() bool }
}

func newAutoPair(flow *pairFlow, driver pairDriver, phone string, out io.Writer) *autoPair {
	a := &autoPair{
		flow:         flow,
		driver:       driver,
		phone:        phone,
		out:          out,
		fastAttempts: autoPairFastAttempts,
		fastDelay:    autoPairFastDelay,
		slowDelay:    autoPairSlowDelay,
	}
	a.after = func(d time.Duration, f func()) { a.setTimer(time.AfterFunc(d, f)) }
	if c, ok := driver.(pairCoder); ok {
		a.coder = c
	}
	return a
}

func (a *autoPair) setTimer(t interface{ Stop() bool }) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.timer = t
}

func (a *autoPair) logf(format string, args ...any) {
	fmt.Fprintf(a.out, format+"\n", args...)
}

// qr runs on every QR code of a session. The first code means the session's
// socket is ready, which is when whatsmeow accepts a pairing-code request.
func (a *autoPair) qr(ctx context.Context, run *pairRun, code string) {
	a.mu.Lock()
	first := a.lastRun != run
	a.lastRun = run
	a.mu.Unlock()

	if a.phone == "" || a.coder == nil {
		a.logf(">>> QR DE PAREAMENTO (WhatsApp > Dispositivos conectados > Conectar dispositivo):")
		qrterminal.GenerateHalfBlock(code, qrterminal.L, a.out)
		return
	}
	if !first {
		return
	}
	go a.requestCode(ctx)
}

func (a *autoPair) requestCode(ctx context.Context) {
	ctx, cancel := context.WithTimeout(ctx, autoPairCodeTimeout)
	defer cancel()
	code, err := a.coder.PairPhone(ctx, a.phone)
	if err != nil {
		a.logf(">>> pareamento: o WhatsApp recusou o pedido de codigo (%s); nova tentativa quando esta sessao expirar", (&security.Redactor{}).Err(err))
		return
	}
	a.logf(">>> CODIGO DE PAREAMENTO: %s (valido por %s)", client.FormatPairingCode(code), autoPairCodeLifetime)
	a.logf(">>>   no celular de %s: WhatsApp > Dispositivos conectados > Conectar dispositivo > Conectar com numero de telefone", forkcfg.MaskPhone(a.phone))
}

// expired schedules the next pairing session.
func (a *autoPair) expired(ctx context.Context) {
	a.mu.Lock()
	a.attempts++
	attempts := a.attempts
	a.mu.Unlock()
	if ctx == nil || ctx.Err() != nil {
		return
	}
	delay := a.fastDelay
	if attempts >= a.fastAttempts {
		delay = a.slowDelay
		a.logf(">>> pareamento: %d sessoes expiraram sem parear; proxima em %s", attempts, delay.Round(time.Minute))
	}
	a.after(delay, func() {
		if ctx.Err() != nil {
			return
		}
		if err := a.flow.start(); err != nil {
			a.logf(">>> pareamento: nao foi possivel abrir nova sessao (%s)", (&security.Redactor{}).Err(err))
		}
	})
}

func (a *autoPair) paired() {
	a.mu.Lock()
	a.attempts = 0
	a.lastRun = nil
	a.mu.Unlock()
	who := ""
	if p, ok := a.driver.(pairedAs); ok {
		if jid := p.PairedJID(); jid != "" {
			who = " COMO " + forkcfg.MaskPhone(jid)
		}
	}
	a.logf(">>> PAREADO%s", who)
}

func (a *autoPair) loggedOut() {
	a.logf(">>> VINCULO DESFEITO (o celular desconectou este aparelho ou o WhatsApp encerrou a sessao); pareando de novo")
}

// stop cancels a pending renewal (tests).
func (a *autoPair) stop() {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.timer != nil {
		a.timer.Stop()
	}
}
