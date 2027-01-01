package protocol

import (
	"fmt"
	"io"
)

// PunchMessage 携带 DCUtR 登记信息或配对结果，规则只发给出口客户端。
type PunchMessage struct {
	RelayID     string   `json:"relay_id,omitempty"`
	RelayTCP    uint16   `json:"relay_tcp,omitempty"`
	SameNetwork bool     `json:"same_network,omitempty"`
	PeerID      string   `json:"peer_id,omitempty"`
	Port        uint16   `json:"port,omitempty"`
	Token       []byte   `json:"token,omitempty"`
	Peer        string   `json:"peer,omitempty"`
	Reason      string   `json:"reason,omitempty"`
	Reject      []string `json:"reject,omitempty"`
	Direct      []string `json:"direct,omitempty"`
}

// WritePunch 写入一帧打洞信令。
func WritePunch(w io.Writer, typ Type, msg PunchMessage) error {
	if typ != Punch && typ != PunchResult {
		return fmt.Errorf("%w: invalid punch type %d", ErrProtocol, typ)
	}
	frame, err := newJSONFrame(typ, msg)
	if err != nil {
		return err
	}
	return NewEncoder(w).WriteFrame(frame)
}

// ParsePunch 校验打洞帧的 CRC 并解析载荷。
func ParsePunch(f *Frame) (PunchMessage, error) {
	var msg PunchMessage
	if (f.Type != Punch && f.Type != PunchResult) || f.Flags != 0 {
		return msg, fmt.Errorf("%w: invalid punch frame", ErrProtocol)
	}
	payload, err := ReadPayload(f)
	if err != nil {
		return msg, err
	}
	return msg, decodeJSON(payload, &msg, "punch")
}

// ReadPunch 读取指定阶段的打洞信令，拒绝应答转换为错误。
func ReadPunch(r io.Reader, want Type) (PunchMessage, error) {
	frame, err := NewDecoder(r).ReadFrame()
	if err != nil {
		return PunchMessage{}, err
	}
	msg, err := ParsePunch(frame)
	if err != nil {
		return PunchMessage{}, err
	}
	if frame.Type == PunchResult && msg.Reason != "" {
		return PunchMessage{}, fmt.Errorf("p2p: %s", msg.Reason)
	}
	if frame.Type != want {
		return PunchMessage{}, fmt.Errorf("%w: expected %d, got %d", ErrProtocol, want, frame.Type)
	}
	return msg, nil
}
