// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package daemonize

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"reflect"
)

// Messages are encoded using a very simple format.
// uint32 kind (little endian)
// uint32 length (little endian)
// length bytes containing the json representation of the message type kind.

// ReadMsg reads a length-prefixed and type-prefixed message.
func ReadMsg(r io.Reader) (interface{}, error) {
	var msgType messageType
	if err := binary.Read(r, binary.LittleEndian, &msgType); err != nil {
		return nil, err
	}

	var msg interface{}
	switch msgType {
	case typeRunRequest:
		msg = &runRequest{}
	case typeRunStarting:
		msg = &runStarting{}
	case typeRunComplete:
		msg = &runComplete{}
	case typeSignalRequest:
		msg = &signalRequest{}
	case typeAck:
		msg = &ack{}
	default:
		return nil, fmt.Errorf("unsupported message type: %d", msgType)
	}

	var length uint32
	if err := binary.Read(r, binary.LittleEndian, &length); err != nil {
		return nil, fmt.Errorf("failed to read message length: %w", err)
	}

	buf := make([]byte, length)
	if length > 0 {
		if _, err := io.ReadFull(r, buf); err != nil {
			return nil, fmt.Errorf("failed to read message body: %w", err)
		}
	}

	if err := json.Unmarshal(buf, msg); err != nil {
		return nil, fmt.Errorf("failed to unmarshal message: %w", err)
	}
	return msg, nil
}

func readKnownMsg[T any](r io.Reader) (*T, error) {
	msg, err := ReadMsg(r)
	if err != nil {
		return nil, err
	}
	t, ok := msg.(*T)
	if !ok {
		return nil, fmt.Errorf("unexpected message type %T, want %T", msg, t)
	}
	return t, nil
}

// encodeMsg encodes the message into a byte slice.
func encodeMsg(msg any) ([]byte, error) {
	var msgType messageType
	switch msg.(type) {
	case *runRequest:
		msgType = typeRunRequest
	case *runStarting:
		msgType = typeRunStarting
	case *runComplete:
		msgType = typeRunComplete
	case *signalRequest:
		msgType = typeSignalRequest
	case *ack:
		msgType = typeAck
	default:
		return nil, fmt.Errorf("unsupported message type: %s", reflect.TypeOf(msg).Name())
	}

	buf := new(bytes.Buffer)

	if err := binary.Write(buf, binary.LittleEndian, msgType); err != nil {
		return nil, fmt.Errorf("failed to write message type: %w", err)
	}

	data, err := json.Marshal(msg)
	if err != nil {
		return nil, fmt.Errorf("failed to marshal message: %w", err)
	}

	length := uint32(len(data))
	if err := binary.Write(buf, binary.LittleEndian, length); err != nil {
		return nil, fmt.Errorf("failed to write message length: %w", err)
	}

	if length > 0 {
		if _, err := buf.Write(data); err != nil {
			return nil, fmt.Errorf("failed to write message data to buffer: %w", err)
		}
	}
	return buf.Bytes(), nil
}

// WriteMsg writes the encoded message to the writer.
func WriteMsg(w io.Writer, msg any) error {
	encoded, err := encodeMsg(msg)
	if err != nil {
		return err
	}
	if _, err := w.Write(encoded); err != nil {
		return fmt.Errorf("failed to write encoded message: %w", err)
	}
	return nil
}
