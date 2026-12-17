package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"io"
)

type phoneStatus struct {
	Platform                string `json:"platform"`
	Model                   string `json:"model"`
	AndroidRelease          string `json:"android_release"`
	SDKInt                  int    `json:"sdk_int"`
	GatewayRunning          bool   `json:"gateway_running"`
	AppNotificationsEnabled bool   `json:"app_notifications_enabled"`
	Interactive             bool   `json:"interactive"`
	DeviceLocked            bool   `json:"device_locked"`
}

type bridgeRequest struct {
	Action  string `json:"action"`
	Package string `json:"package,omitempty"`
	Limit   int    `json:"limit,omitempty"`
}

type bridgeReply struct {
	Status        *phoneStatus          `json:"status"`
	Notifications []notificationPreview `json:"notifications"`
	Error         string                `json:"error"`
}

type bridgeResult struct {
	value bridgeReply
	err   error
}

// Only one exchange owns the pipes at a time. A cancelled caller can leave
// while the worker drains its reply before issuing another request.
type pipeBridge struct {
	requests chan bridgeCall
	done     chan struct{}
}

func newPipeBridge(input io.Reader, output io.Writer) *pipeBridge {
	bridge := &pipeBridge{requests: make(chan bridgeCall), done: make(chan struct{})}
	replies := make(chan []byte, 1)
	go func() {
		defer close(bridge.done)
		defer close(replies)
		scanner := bufio.NewScanner(input)
		scanner.Buffer(make([]byte, 1024), 64<<10)
		for scanner.Scan() {
			reply := append([]byte(nil), scanner.Bytes()...)
			select {
			case replies <- reply:
			default:
				// One frame is expected per request. End the bridge if the
				// peer sends extra frames faster than they can be consumed.
				return
			}
		}
	}()
	go func() {
		encoder := json.NewEncoder(output)
		for {
			select {
			case <-bridge.done:
				return
			case call := <-bridge.requests:
				value, err := exchangeBridge(encoder, replies, call.request)
				call.result <- bridgeResult{value, err}
			}
		}
	}()
	return bridge
}

type bridgeCall struct {
	request bridgeRequest
	result  chan bridgeResult
}

func exchangeBridge(encoder *json.Encoder, replies <-chan []byte, request bridgeRequest) (bridgeReply, error) {
	if err := encoder.Encode(request); err != nil {
		return bridgeReply{}, err
	}
	line, ok := <-replies
	if !ok {
		return bridgeReply{}, io.EOF
	}
	var reply bridgeReply
	if err := json.Unmarshal(line, &reply); err != nil {
		return bridgeReply{}, err
	}
	switch reply.Error {
	case "":
		return reply, nil
	case "notification_access_required":
		return bridgeReply{}, errors.New("enable notification access for AgentDock on the phone")
	case "notification_listener_unavailable":
		return bridgeReply{}, errors.New("Android's notification listener is currently disconnected")
	case "notification_source_not_allowed":
		return bridgeReply{}, errors.New("allow this app in AgentDock's notification sources on the phone")
	case "notification_history_disabled":
		return bridgeReply{}, errors.New("enable notification history for this app in AgentDock on the phone")
	case "notification_history_unavailable":
		return bridgeReply{}, errors.New("AgentDock could not read saved notification previews")
	default:
		return bridgeReply{}, errors.New("Android bridge could not complete the request")
	}
}

func (b *pipeBridge) call(ctx context.Context, request bridgeRequest) (bridgeReply, error) {
	result := make(chan bridgeResult, 1)
	select {
	case b.requests <- bridgeCall{request, result}:
	case <-b.done:
		return bridgeReply{}, io.EOF
	case <-ctx.Done():
		return bridgeReply{}, ctx.Err()
	}
	select {
	case reply := <-result:
		return reply.value, reply.err
	case <-ctx.Done():
		return bridgeReply{}, ctx.Err()
	}
}

func (b *pipeBridge) status(ctx context.Context) (phoneStatus, error) {
	reply, err := b.call(ctx, bridgeRequest{Action: "phone_status"})
	if err != nil {
		return phoneStatus{}, err
	}
	if reply.Status == nil || reply.Status.Platform != "android" || reply.Status.SDKInt < 1 {
		return phoneStatus{}, errors.New("Android bridge returned incomplete status")
	}
	return *reply.Status, nil
}

func (b *pipeBridge) notifications(ctx context.Context, pkg string, limit int) ([]notificationPreview, error) {
	return b.readNotifications(ctx, notificationTool, pkg, limit)
}

func (b *pipeBridge) notificationHistory(ctx context.Context, pkg string, limit int) ([]notificationPreview, error) {
	return b.readNotifications(ctx, notificationHistoryTool, pkg, limit)
}

func (b *pipeBridge) readNotifications(ctx context.Context, action, pkg string, limit int) ([]notificationPreview, error) {
	reply, err := b.call(ctx, bridgeRequest{Action: action, Package: pkg, Limit: limit})
	if err != nil {
		return nil, err
	}
	if reply.Notifications == nil {
		return nil, errors.New("Android bridge returned an invalid notification list")
	}
	return filterPreviews(reply.Notifications, pkg, limit), nil
}
