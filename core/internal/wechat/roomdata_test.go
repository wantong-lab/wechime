package wechat

import (
	"bytes"
	"fmt"
	"strings"
	"testing"
)

func protoVarint(v uint64) []byte {
	var out []byte
	for v >= 0x80 {
		out = append(out, byte(v)|0x80)
		v >>= 7
	}
	out = append(out, byte(v))
	return out
}

func protoTag(field, wire uint64) []byte {
	return protoVarint(field<<3 | wire)
}

func protoBytesField(field uint64, data []byte) []byte {
	out := append([]byte{}, protoTag(field, 2)...)
	out = append(out, protoVarint(uint64(len(data)))...)
	out = append(out, data...)
	return out
}

func protoStringField(field uint64, s string) []byte {
	return protoBytesField(field, []byte(s))
}

func protoRoomDataUser(user, display string) []byte {
	var out []byte
	out = append(out, protoStringField(1, user)...)
	out = append(out, protoStringField(2, display)...)
	return out
}

func protoRoomData(users ...[2]string) []byte {
	var out []byte
	for _, u := range users {
		out = append(out, protoBytesField(1, protoRoomDataUser(u[0], u[1]))...)
	}
	return out
}

func TestParseRoomDataBasicAndUnknownFields(t *testing.T) {
	payload := protoRoomData(
		[2]string{"wxid_1", "张三"},
		[2]string{"wxid_2", "李四"},
	)
	got := ParseRoomData(payload)
	if len(got) != 2 || got["wxid_1"] != "张三" || got["wxid_2"] != "李四" {
		t.Fatalf("ParseRoomData = %v", got)
	}

	// Interleave every unknown wire type (0 varint, 1 64-bit, 5 32-bit,
	// 2 length-delimited) at both top level and inside RoomDataUser.
	var mixed []byte
	mixed = append(mixed, protoTag(9, 0)...)
	mixed = append(mixed, protoVarint(123456789)...)
	mixed = append(mixed, protoTag(10, 1)...)
	mixed = append(mixed, bytes.Repeat([]byte{0xab}, 8)...)
	mixed = append(mixed, protoTag(11, 5)...)
	mixed = append(mixed, bytes.Repeat([]byte{0xcd}, 4)...)
	mixed = append(mixed, protoBytesField(12, []byte("ignored"))...)

	var user []byte
	user = append(user, protoStringField(1, "wxid_3")...)
	user = append(user, protoTag(7, 0)...)
	user = append(user, protoVarint(42)...)
	user = append(user, protoTag(8, 1)...)
	user = append(user, bytes.Repeat([]byte{0x11}, 8)...)
	user = append(user, protoTag(9, 5)...)
	user = append(user, bytes.Repeat([]byte{0x22}, 4)...)
	user = append(user, protoBytesField(10, []byte("skip"))...)
	user = append(user, protoStringField(2, "王五")...)
	mixed = append(mixed, protoBytesField(1, user)...)
	mixed = append(mixed, protoBytesField(1, protoRoomDataUser("wxid_4", "赵六"))...)

	got = ParseRoomData(mixed)
	if len(got) != 2 || got["wxid_3"] != "王五" || got["wxid_4"] != "赵六" {
		t.Fatalf("ParseRoomData mixed = %v", got)
	}

	// Empty / nil inputs.
	if len(ParseRoomData(nil)) != 0 || len(ParseRoomData([]byte{})) != 0 {
		t.Fatal("empty input should yield empty map")
	}
	// Entries with missing display name are still keyed by userName.
	got = ParseRoomData(protoBytesField(1, protoStringField(1, "wxid_only")))
	if v, ok := got["wxid_only"]; !ok || v != "" {
		t.Fatalf("userName-only entry = %v", got)
	}
}

func TestParseRoomDataMalformedAndTruncatedNeverPanic(t *testing.T) {
	valid := protoRoomData(
		[2]string{"wxid_1", "张三"},
		[2]string{"wxid_2", "李四"},
	)
	for i := 0; i < len(valid); i++ {
		truncated := valid[:i]
		func() {
			defer func() {
				if r := recover(); r != nil {
					t.Fatalf("ParseRoomData panicked at truncation %d: %v", i, r)
				}
			}()
			_ = ParseRoomData(truncated)
		}()
	}
	corrupt := [][]byte{
		{0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff}, // overlong varint
		{0x08, 0x96, 0x01},                   // unknown varint field
		{0x0a, 0xff, 0xff, 0xff, 0xff, 0x0f}, // huge length
		{0x0e},                               // invalid wire type 6
		{0x0b},                               // unsupported group wire type 3
		{0x0a, 0x02, 0x0a, 0x7f},             // truncated user string
	}
	for i, c := range corrupt {
		func() {
			defer func() {
				if r := recover(); r != nil {
					t.Fatalf("ParseRoomData panicked on corrupt case %d: %v", i, r)
				}
			}()
			_ = ParseRoomData(c)
		}()
	}
}

func TestParseRoomDataCapsEntriesAt2000(t *testing.T) {
	var payload []byte
	for i := 0; i < 2005; i++ {
		payload = append(payload, protoBytesField(1, protoRoomDataUser(
			fmt.Sprintf("wxid_%04d", i),
			"成员",
		))...)
	}
	got := ParseRoomData(payload)
	if len(got) != 2000 {
		t.Fatalf("decoded %d entries, want 2000 cap", len(got))
	}
	if _, ok := got["wxid_0000"]; !ok {
		t.Fatal("first entry missing")
	}
	if _, ok := got["wxid_1999"]; !ok {
		t.Fatal("2000th entry missing")
	}
	if _, ok := got["wxid_2000"]; ok {
		t.Fatal("entry past cap should not be decoded")
	}
}

func TestParseRoomDataUtf8DisplayNames(t *testing.T) {
	long := strings.Repeat("长", 100)
	got := ParseRoomData(protoRoomData([2]string{"wxid_a", long}))
	if got["wxid_a"] != long {
		t.Fatalf("long utf8 display name mismatch")
	}
}

func TestParseRoomMembersWireOrderAndLastWriteWins(t *testing.T) {
	payload := protoRoomData(
		[2]string{"wxid_c", "丙"},
		[2]string{"wxid_a", "甲"},
		[2]string{"wxid_c", "丙新版"},
		[2]string{"", "空用户"},
		[2]string{"wxid_b", "乙"},
		[2]string{"wxid_a", ""},
	)
	names, order := ParseRoomMembers(payload)
	wantOrder := []string{"wxid_c", "wxid_a", "wxid_b"}
	if len(order) != len(wantOrder) {
		t.Fatalf("order = %v, want %v", order, wantOrder)
	}
	for i, want := range wantOrder {
		if order[i] != want {
			t.Fatalf("order[%d] = %q, want %q (all=%v)", i, order[i], want, order)
		}
	}
	if names["wxid_c"] != "丙新版" {
		t.Fatalf("last-write-wins for wxid_c = %q", names["wxid_c"])
	}
	if v, ok := names["wxid_a"]; !ok || v != "" {
		t.Fatalf("last-write-wins empty value for wxid_a = %q ok=%v", v, ok)
	}
	if names["wxid_b"] != "乙" {
		t.Fatalf("wxid_b = %q", names["wxid_b"])
	}
	if _, ok := names[""]; ok {
		t.Fatal("empty userName must not be keyed")
	}

	// Fresh containers: callers cannot mutate the decoded result or order.
	names["wxid_b"] = "篡改"
	order[0] = "篡改"
	names2, order2 := ParseRoomMembers(payload)
	if names2["wxid_b"] != "乙" || order2[0] != "wxid_c" {
		t.Fatalf("returned containers are not fresh: %v %v", names2, order2)
	}
}

func TestParseRoomMembersCapsAndTruncation(t *testing.T) {
	var payload []byte
	for i := 0; i < 2005; i++ {
		payload = append(payload, protoBytesField(1, protoRoomDataUser(
			fmt.Sprintf("wxid_%04d", i),
			"成员",
		))...)
	}
	names, order := ParseRoomMembers(payload)
	if len(names) != 2000 || len(order) != 2000 {
		t.Fatalf("decoded names=%d order=%d, want 2000 cap", len(names), len(order))
	}
	if order[1999] != "wxid_1999" {
		t.Fatalf("2000th order entry = %q", order[1999])
	}
	if _, ok := names["wxid_2000"]; ok {
		t.Fatal("entry past cap should not be decoded")
	}

	// Truncated/corrupt payloads never panic and preserve the decoded prefix.
	valid := protoRoomData([2]string{"wxid_1", "甲"}, [2]string{"wxid_2", "乙"})
	for i := 0; i < len(valid); i++ {
		func() {
			defer func() {
				if r := recover(); r != nil {
					t.Fatalf("ParseRoomMembers panicked at truncation %d: %v", i, r)
				}
			}()
			n, o := ParseRoomMembers(valid[:i])
			if n == nil || o == nil {
				t.Fatalf("truncation %d returned nil containers", i)
			}
		}()
	}
	corrupt := [][]byte{
		{0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff},
		{0x08, 0x96, 0x01},
		{0x0a, 0xff, 0xff, 0xff, 0xff, 0x0f},
		{0x0e},
		{0x0b},
		{0x0a, 0x02, 0x0a, 0x7f},
	}
	for i, c := range corrupt {
		func() {
			defer func() {
				if r := recover(); r != nil {
					t.Fatalf("ParseRoomMembers panicked on corrupt case %d: %v", i, r)
				}
			}()
			_, _ = ParseRoomMembers(c)
		}()
	}
}
