package scraper

import (
	"context"
	"errors"
	"net/url"
	"sync"

	"github.com/go-rod/rod"
	"github.com/go-rod/rod/lib/cdp"
	"github.com/go-rod/rod/lib/proto"
)

// interceptRequests pauses the page's requests and lets allow decide each one.
// u is nil for a URL Chromium accepts and Go cannot parse. With via set it also
// signs in to that proxy, and then only documents are paused: everything else
// is checked by the proxy. Without via, a sign-in is left to Chromium and every
// request is paused. The returned func stops the interception.
//
// go-rod's HijackRouter cannot answer a sign-in request, hence this.
func interceptRequests(page *rod.Page, via *egressProxy, allow func(u *url.URL, document bool) bool) (func(), error) {
	ctx, cancel := context.WithCancel(context.Background())
	// Not the caller's context: the page stays guarded while it closes.
	p := page.Context(ctx)
	if err := (proto.FetchEnable{
		Patterns:           pausePatterns(via == nil),
		HandleAuthRequests: via != nil,
	}).Call(p); err != nil {
		cancel()
		return nil, err
	}
	var answered sync.Map // request id -> signed in once
	wait := p.EachEvent(
		func(e *proto.FetchRequestPaused) { go answerPaused(p, e, allow) },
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

// pausePatterns says what is paused: documents only behind the filtering
// proxy, every request without it (unfiltered).
func pausePatterns(unfiltered bool) []*proto.FetchRequestPattern {
	pattern := &proto.FetchRequestPattern{URLPattern: "*"}
	if !unfiltered {
		pattern.ResourceType = proto.NetworkResourceTypeDocument
	}
	return []*proto.FetchRequestPattern{pattern}
}

// answerPaused decides one paused request of session s.
func answerPaused(s proto.Client, e *proto.FetchRequestPaused, allow func(u *url.URL, document bool) bool) {
	u, err := url.Parse(e.Request.URL)
	if err != nil {
		u = nil
	}
	if allow(u, e.ResourceType == proto.NetworkResourceTypeDocument) {
		_ = proto.FetchContinueRequest{RequestID: e.RequestID}.Call(s)
		return
	}
	_ = proto.FetchFailRequest{RequestID: e.RequestID, ErrorReason: proto.NetworkErrorReasonBlockedByClient}.Call(s)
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

// guardChildTargets covers the frames Chromium runs in another process. Each
// is a target of its own, and the page's interception sees only its first
// document, not what it loads afterwards. Every such frame is held before it
// runs, gets the same checks as the page, and is then let go. failed is called
// for a target that could not be given its checks: it stays held. The returned
// func stops the guard.
//
// Workers and worklets are held too, since Chromium offers no way to hold
// frames alone, and let go at once: what they load is paused with the requests
// of their page.
func guardChildTargets(page *rod.Page, unfiltered bool, allow func(u *url.URL, document bool) bool, failed func()) (func(), error) {
	ctx, cancel := context.WithCancel(context.Background())
	browser := page.Browser().Context(ctx)
	events := browser.Event() // before the first target can attach
	attach := proto.TargetSetAutoAttach{AutoAttach: true, WaitForDebuggerOnStart: true, Flatten: true}
	if err := attach.Call(page.Context(ctx)); err != nil {
		cancel()
		return nil, err
	}
	go func() {
		frames := map[proto.TargetSessionID]bool{}
		for msg := range events {
			if msg.SessionID != page.SessionID && !frames[msg.SessionID] {
				continue
			}
			frame := cdpSession{browser, msg.SessionID, ctx}
			switch msg.Method {
			case "Target.attachedToTarget":
				var e proto.TargetAttachedToTarget
				if !msg.Load(&e) {
					continue
				}
				frames[e.SessionID] = true
				started := cdpSession{browser, e.SessionID, ctx}
				go func() {
					var err error
					isFrame := e.TargetInfo.Type == "iframe"
					switch {
					case e.TargetInfo.Type == "worker" || e.TargetInfo.Type == "worklet":
					case isFrame || unfiltered:
						err = (proto.FetchEnable{Patterns: pausePatterns(unfiltered)}).Call(started)
						if err == nil && isFrame && unfiltered {
							if err = (proto.PageEnable{}).Call(started); err == nil {
								_, err = (proto.PageAddScriptToEvaluateOnNewDocument{Source: noPeerConnections + "\n" + noServiceWorkers, RunImmediately: true}).Call(started)
							}
							if err == nil {
								err = passServiceWorkers(started)
							}
						}
						if err == nil {
							err = attach.Call(started) // what starts inside it
						}
					default:
						// Behind the filtering proxy, and no frame: it loads no
						// documents, and the proxy checks its connections.
					}
					switch {
					case err == nil || targetGone(ctx, err):
						// Checked, or ended meanwhile and in need of no checks.
						_ = proto.RuntimeRunIfWaitingForDebugger{}.Call(started)
					case !isFrame && noSuchMethod(err):
						// A kind of target that cannot be checked stays held:
						// it never runs, and the page is read without it.
					default:
						failed() // stays held too
					}
				}()
			case "Target.detachedFromTarget":
				var e proto.TargetDetachedFromTarget
				if msg.Load(&e) {
					delete(frames, e.SessionID)
				}
			case "Fetch.requestPaused":
				var e proto.FetchRequestPaused
				if msg.SessionID != page.SessionID && msg.Load(&e) {
					go answerPaused(frame, &e, allow)
				}
			}
		}
	}()
	return cancel, nil
}

// noSuchMethod reports a call the target has no method for.
func noSuchMethod(err error) bool {
	var failure *cdp.Error
	return errors.As(err, &failure) && failure.Code == -32601
}

// targetGone reports a call that failed because its target ended, or because
// the guard itself was stopped.
func targetGone(ctx context.Context, err error) bool {
	var failure *cdp.Error
	return ctx.Err() != nil || (errors.As(err, &failure) && failure.Code == -32001)
}
