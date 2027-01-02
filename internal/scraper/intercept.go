package scraper

import (
	"context"
	"net/url"
	"sync"

	"github.com/go-rod/rod"
	"github.com/go-rod/rod/lib/proto"
)

// interceptRequests pauses the page's requests and lets allow decide each one.
// u is nil for a URL Chromium accepts and Go cannot parse. With via set it also
// signs in to that proxy, and then only documents are paused: everything else
// is checked by the proxy. Without via, a sign-in is left to Chromium. The
// returned func stops the interception.
//
// go-rod's HijackRouter cannot answer a sign-in request, hence this.
func interceptRequests(page *rod.Page, via *egressProxy, allow func(u *url.URL, document bool) bool) (func(), error) {
	ctx, cancel := context.WithCancel(context.Background())
	// Not the caller's context: the page stays guarded while it closes.
	p := page.Context(ctx)
	pattern := &proto.FetchRequestPattern{URLPattern: "*"}
	if via != nil {
		pattern.ResourceType = proto.NetworkResourceTypeDocument
	}
	if err := (proto.FetchEnable{
		Patterns:           []*proto.FetchRequestPattern{pattern},
		HandleAuthRequests: via != nil,
	}).Call(p); err != nil {
		cancel()
		return nil, err
	}
	var answered sync.Map // request id -> signed in once
	wait := p.EachEvent(
		func(e *proto.FetchRequestPaused) {
			go func() {
				u, err := url.Parse(e.Request.URL)
				if err != nil {
					u = nil
				}
				if allow(u, e.ResourceType == proto.NetworkResourceTypeDocument) {
					_ = proto.FetchContinueRequest{RequestID: e.RequestID}.Call(p)
					return
				}
				_ = proto.FetchFailRequest{RequestID: e.RequestID, ErrorReason: proto.NetworkErrorReasonBlockedByClient}.Call(p)
			}()
		},
		func(e *proto.FetchAuthRequired) {
			answer := &proto.FetchAuthChallengeResponse{Response: proto.FetchAuthChallengeResponseResponseDefault}
			c := e.AuthChallenge
			if via != nil && c != nil && c.Source == proto.FetchAuthChallengeSourceProxy && via.ownsChallenge(c.Origin) {
				if _, again := answered.LoadOrStore(e.RequestID, true); again {
					answer.Response = proto.FetchAuthChallengeResponseResponseCancelAuth
				} else {
					answer.Response = proto.FetchAuthChallengeResponseResponseProvideCredentials
					answer.Username, answer.Password = egressUser, via.password
				}
			}
			go func() {
				_ = proto.FetchContinueWithAuth{RequestID: e.RequestID, AuthChallengeResponse: answer}.Call(p)
			}()
		},
	)
	go wait()
	return func() {
		_ = proto.FetchDisable{}.Call(p.Timeout(livenessCheckTimeout))
		cancel()
	}, nil
}

// cdpSession speaks to one CDP session that go-rod has no object for.
type cdpSession struct {
	browser *rod.Browser
	id      proto.TargetSessionID
	ctx     context.Context
}

func (s cdpSession) Call(ctx context.Context, _, method string, params any) ([]byte, error) {
	return s.browser.Call(ctx, string(s.id), method, params)
}
func (s cdpSession) GetSessionID() proto.TargetSessionID { return s.id }
func (s cdpSession) GetContext() context.Context         { return s.ctx }

// guardChildTargets covers what a page starts outside its own session: workers,
// and frames Chromium runs in another process. The page's own interception
// does not see their requests. Each such target is held before it runs, gets
// the same request check, and is then let go. socket is called for every
// WebSocket one of them opens. The returned func stops the guard.
func guardChildTargets(page *rod.Page, allow func(u *url.URL, document bool) bool, socket func(rawURL string)) (func(), error) {
	ctx, cancel := context.WithCancel(context.Background())
	browser := page.Browser().Context(ctx)
	events := browser.Event() // before the first child can attach
	attach := proto.TargetSetAutoAttach{AutoAttach: true, WaitForDebuggerOnStart: true, Flatten: true}
	if err := attach.Call(page.Context(ctx)); err != nil {
		cancel()
		return nil, err
	}
	go func() {
		children := map[proto.TargetSessionID]bool{}
		for msg := range events {
			if msg.SessionID != page.SessionID && !children[msg.SessionID] {
				continue
			}
			child := cdpSession{browser, msg.SessionID, ctx}
			switch msg.Method {
			case "Target.attachedToTarget":
				var e proto.TargetAttachedToTarget
				if !msg.Load(&e) {
					continue
				}
				children[e.SessionID] = true
				started := cdpSession{browser, e.SessionID, ctx}
				go func() {
					// Whatever fails here, the target is let go: one that stays
					// held would stall its page.
					_ = proto.FetchEnable{Patterns: []*proto.FetchRequestPattern{{URLPattern: "*"}}}.Call(started)
					_ = proto.NetworkEnable{}.Call(started)
					_ = attach.Call(started)
					_ = proto.RuntimeRunIfWaitingForDebugger{}.Call(started)
				}()
			case "Target.detachedFromTarget":
				var e proto.TargetDetachedFromTarget
				if msg.Load(&e) {
					delete(children, e.SessionID)
				}
			case "Fetch.requestPaused":
				var e proto.FetchRequestPaused
				if msg.SessionID == page.SessionID || !msg.Load(&e) {
					continue
				}
				go func() {
					u, err := url.Parse(e.Request.URL)
					if err != nil {
						u = nil
					}
					if allow(u, e.ResourceType == proto.NetworkResourceTypeDocument) {
						_ = proto.FetchContinueRequest{RequestID: e.RequestID}.Call(child)
						return
					}
					_ = proto.FetchFailRequest{RequestID: e.RequestID, ErrorReason: proto.NetworkErrorReasonBlockedByClient}.Call(child)
				}()
			case "Network.webSocketCreated":
				var e proto.NetworkWebSocketCreated
				if msg.SessionID != page.SessionID && msg.Load(&e) {
					go socket(e.URL)
				}
			}
		}
	}()
	return cancel, nil
}
