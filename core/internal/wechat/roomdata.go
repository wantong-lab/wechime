package wechat

import (
	"strings"
	"unicode/utf8"
)

// maxRoomDataEntries bounds how many RoomDataUser entries ParseRoomData will
// decode from one chat_room.ext_buffer blob.
const maxRoomDataEntries = 2000

// ParseRoomData decodes WeChat 4.x chat_room.ext_buffer protobuf payloads into
// a userName -> displayName map without any protobuf dependency.
//
// Wire layout:
//
//	RoomData     { repeated RoomDataUser user = 1; } // wire type 2
//	RoomDataUser { string userName = 1; string displayName = 2; }
//
// Unknown fields/wire types are skipped cleanly (0 varint, 1 64-bit,
// 2 length-delimited, 5 32-bit). Truncated or corrupt blobs never panic; the
// decoder stops at the first malformed field and returns everything decoded so
// far. At most 2000 user entries are decoded.
func ParseRoomData(buf []byte) map[string]string {
	names, _ := ParseRoomMembers(buf)
	return names
}

// ParseRoomMembers decodes WeChat 4.x chat_room.ext_buffer protobuf payloads
// into a last-write-wins userName -> displayName map plus the deduplicated
// first-appearance protobuf wire order of non-empty userNames.
//
// Wire layout:
//
//	RoomData     { repeated RoomDataUser user = 1; } // wire type 2
//	RoomDataUser { string userName = 1; string displayName = 2; }
//
// Unknown fields/wire types are skipped cleanly (0 varint, 1 64-bit,
// 2 length-delimited, 5 32-bit). Truncated or corrupt blobs never panic; the
// decoder stops at the first malformed field and returns everything decoded so
// far. At most 2000 user entries are decoded. Both returned containers are
// freshly allocated and immutable to callers.
func ParseRoomMembers(buf []byte) (names map[string]string, order []string) {
	names = map[string]string{}
	order = []string{}
	if len(buf) == 0 {
		return names, order
	}
	entries := 0
	i := 0
	for i < len(buf) && entries < maxRoomDataEntries {
		tag, next, ok := readProtoVarint(buf, i)
		if !ok {
			break
		}
		i = next
		fieldNum := tag >> 3
		wireType := tag & 0x7
		if fieldNum == 0 {
			break
		}
		if fieldNum == 1 && wireType == 2 {
			length, next, ok := readProtoVarint(buf, i)
			if !ok {
				break
			}
			i = next
			if length > uint64(len(buf)-i) {
				break
			}
			end := i + int(length)
			user, display, ok := parseRoomDataUser(buf[i:end])
			if ok {
				entries++
				if user != "" {
					if _, seen := names[user]; !seen {
						order = append(order, user)
					}
					names[user] = display
				}
			}
			i = end
			continue
		}
		next, ok = skipProtoField(buf, i, wireType)
		if !ok {
			break
		}
		i = next
	}
	return names, order
}

func parseRoomDataUser(buf []byte) (userName, displayName string, ok bool) {
	if len(buf) == 0 {
		return "", "", false
	}
	i := 0
	for i < len(buf) {
		tag, next, ok := readProtoVarint(buf, i)
		if !ok {
			return "", "", false
		}
		i = next
		fieldNum := tag >> 3
		wireType := tag & 0x7
		if fieldNum == 0 {
			return "", "", false
		}
		if (fieldNum == 1 || fieldNum == 2) && wireType == 2 {
			length, next, ok := readProtoVarint(buf, i)
			if !ok {
				return "", "", false
			}
			i = next
			if length > uint64(len(buf)-i) {
				return "", "", false
			}
			end := i + int(length)
			raw := buf[i:end]
			if !utf8.Valid(raw) {
				return "", "", false
			}
			value := strings.TrimSpace(string(raw))
			if fieldNum == 1 {
				userName = value
			} else {
				displayName = value
			}
			i = end
			continue
		}
		next, ok = skipProtoField(buf, i, wireType)
		if !ok {
			return "", "", false
		}
		i = next
	}
	return userName, displayName, true
}

func readProtoVarint(buf []byte, i int) (value uint64, next int, ok bool) {
	var shift uint
	for i < len(buf) {
		b := buf[i]
		i++
		if shift >= 64 {
			return 0, i, false
		}
		value |= uint64(b&0x7f) << shift
		if b&0x80 == 0 {
			return value, i, true
		}
		shift += 7
	}
	return 0, i, false
}

func skipProtoField(buf []byte, i int, wireType uint64) (int, bool) {
	switch wireType {
	case 0: // varint
		_, next, ok := readProtoVarint(buf, i)
		return next, ok
	case 1: // 64-bit
		if len(buf)-i < 8 {
			return i, false
		}
		return i + 8, true
	case 2: // length-delimited
		length, next, ok := readProtoVarint(buf, i)
		if !ok {
			return i, false
		}
		if length > uint64(len(buf)-next) {
			return i, false
		}
		return next + int(length), true
	case 5: // 32-bit
		if len(buf)-i < 4 {
			return i, false
		}
		return i + 4, true
	default:
		// Groups (3/4) or invalid wire types: stop cleanly.
		return i, false
	}
}
