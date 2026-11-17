package ldap

import (
	"fmt"
	"net"
	"sync"
	"testing"

	ber "github.com/go-asn1-ber/asn1-ber"
)

// fakeLDAPServer 最小 LDAP 协议服务（仅 Bind/Search/Unbind，明文 389 形态）：
// 用于 Client 的集成级测试——真实 TCP 往返、BER 编解码、两次 Bind 的认证语义，
// 不 mock Client 内部任何路径。
type fakeLDAPServer struct {
	ln           net.Listener
	bindDN       string
	bindPassword string
	// users 按 uid 索引；Authenticate 流程 = 服务账号 Bind → 搜索 uid → 用户 DN Bind
	users map[string]fakeLDAPUser

	mu        sync.Mutex
	bindCalls []string // 记录每次 Bind 的 DN（断言服务账号/用户两段式绑定）
}

type fakeLDAPUser struct {
	dn       string
	uid      string
	mail     string
	password string
}

// LDAP APPLICATION 类标签号（asn1-ber 只定义 Universal 标签，LDAP 应用标签在 go-ldap 包内）
const (
	appBindRequest    ber.Tag = 0
	appBindResponse   ber.Tag = 1
	appSearchResEntry ber.Tag = 4
	appSearchResDone  ber.Tag = 5
)

func newFakeLDAPServer(t *testing.T) *fakeLDAPServer {
	t.Helper()
	s := &fakeLDAPServer{
		bindDN:       "cn=svc,dc=example,dc=org",
		bindPassword: "svc-secret",
		users: map[string]fakeLDAPUser{
			"alice": {dn: "uid=alice,ou=people,dc=example,dc=org", uid: "alice", mail: "alice@example.org", password: "alice-pass"},
			"bob":   {dn: "uid=bob,ou=people,dc=example,dc=org", uid: "bob", mail: "bob@example.org", password: "bob-pass"},
		},
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("fake LDAP 监听失败: %v", err)
	}
	s.ln = ln
	go s.serve()
	t.Cleanup(func() { _ = ln.Close() })
	return s
}

func (s *fakeLDAPServer) addr() (string, int) {
	host, portStr, _ := net.SplitHostPort(s.ln.Addr().String())
	var port int
	_, _ = fmt.Sscanf(portStr, "%d", &port)
	return host, port
}

func (s *fakeLDAPServer) bindCallsSnapshot() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.bindCalls...)
}

func (s *fakeLDAPServer) serve() {
	for {
		conn, err := s.ln.Accept()
		if err != nil {
			return
		}
		go s.handle(conn)
	}
}

func (s *fakeLDAPServer) handle(conn net.Conn) {
	defer conn.Close()
	for {
		packet, err := ber.ReadPacket(conn)
		if err != nil {
			return
		}
		if len(packet.Children) < 2 {
			return
		}
		// asn1-ber 把整数解为 int64：LDAP messageID 需转回 uint64 与 go-ldap 客户端对齐
		msgID64, _ := packet.Children[0].Value.(int64)
		msgID := uint64(msgID64)
		op := packet.Children[1]
		switch {
		case op.ClassType == ber.ClassApplication && op.Tag == 2: // UnbindRequest
			return
		case op.ClassType == ber.ClassApplication && op.Tag == 0: // BindRequest
			s.handleBind(conn, msgID, op)
		case op.ClassType == ber.ClassApplication && op.Tag == 3: // SearchRequest
			s.handleSearch(conn, msgID, op)
		default:
			// 未支持的协议操作统一回 protocolError（2）
			s.sendResult(conn, msgID, 5, 2, "unsupported operation")
			return
		}
	}
}

func (s *fakeLDAPServer) handleBind(conn net.Conn, msgID uint64, op *ber.Packet) {
	if len(op.Children) < 3 {
		s.sendResult(conn, msgID, 1, 2, "malformed bind")
		return
	}
	name := op.Children[1].Data.String()
	password := op.Children[2].Data.String()

	s.mu.Lock()
	s.bindCalls = append(s.bindCalls, name)
	s.mu.Unlock()

	switch {
	case name == s.bindDN && password == s.bindPassword:
		s.sendResult(conn, msgID, 1, 0, "")
	case name == s.bindDN:
		s.sendResult(conn, msgID, 1, 49, "invalid service credentials") // invalidCredentials
	default:
		// 用户 DN 两段式绑定：按 DN 找用户校验密码
		for _, u := range s.users {
			if u.dn == name {
				if u.password == password {
					s.sendResult(conn, msgID, 1, 0, "")
				} else {
					s.sendResult(conn, msgID, 1, 49, "invalid user credentials")
				}
				return
			}
		}
		s.sendResult(conn, msgID, 1, 49, "no such object")
	}
}

func (s *fakeLDAPServer) handleSearch(conn net.Conn, msgID uint64, op *ber.Packet) {
	// SearchRequest children: base, scope, deref, sizeLimit, timeLimit, typesOnly, filter, attrs
	if len(op.Children) < 7 {
		s.sendResult(conn, msgID, 5, 2, "malformed search")
		return
	}
	filter := op.Children[6]
	uidFilter := ""
	if filter.ClassType == ber.ClassContext && filter.Tag == 3 && len(filter.Children) == 2 {
		attr := filter.Children[0].Data.String()
		value := filter.Children[1].Data.String()
		if attr == "uid" {
			uidFilter = value
		}
	}
	for _, u := range s.users {
		if uidFilter != "" && u.uid != uidFilter {
			continue
		}
		conn.Write(s.entryPacket(msgID, u).Bytes())
	}
	// SearchResultDone（Application 5）：success
	done := s.ldapResult(0, "")
	s.sendMessage(conn, msgID, s.applicationPacket(appSearchResDone, done.Children, "SearchResultDone"))
}

func (s *fakeLDAPServer) entryPacket(msgID uint64, u fakeLDAPUser) *ber.Packet {
	attrs := ber.NewSequence("attributes")
	for _, attr := range []struct{ name, value string }{
		{"uid", u.uid},
		{"mail", u.mail},
	} {
		pa := ber.NewSequence("PartialAttribute")
		pa.AppendChild(ber.NewString(ber.ClassUniversal, ber.TypePrimitive, ber.TagOctetString, attr.name, "type"))
		values := ber.Encode(ber.ClassUniversal, ber.TypeConstructed, ber.TagSet, nil, "values")
		values.AppendChild(ber.NewString(ber.ClassUniversal, ber.TypePrimitive, ber.TagOctetString, attr.value, "value"))
		pa.AppendChild(values)
		attrs.AppendChild(pa)
	}
	entry := ber.NewSequence("SearchResultEntry")
	entry.AppendChild(ber.NewString(ber.ClassUniversal, ber.TypePrimitive, ber.TagOctetString, u.dn, "objectName"))
	entry.AppendChild(attrs)
	return s.message(msgID, s.applicationPacket(appSearchResEntry, entry.Children, "SearchResultEntry"))
}

// applicationPacket 构造 APPLICATION 类协议操作包：
// 注意 ber.Encode 的 value 参数不参与构造类序列化，children 必须显式 AppendChild
func (s *fakeLDAPServer) applicationPacket(tag ber.Tag, children []*ber.Packet, desc string) *ber.Packet {
	op := ber.Encode(ber.ClassApplication, ber.TypeConstructed, tag, nil, desc)
	for _, c := range children {
		op.AppendChild(c)
	}
	return op
}

func (s *fakeLDAPServer) sendResult(conn net.Conn, msgID uint64, appTag ber.Tag, code int, diag string) {
	res := s.ldapResult(code, diag)
	conn.Write(s.message(msgID, s.applicationPacket(appTag, res.Children, "response")).Bytes())
}

func (s *fakeLDAPServer) ldapResult(code int, diag string) *ber.Packet {
	res := ber.NewSequence("LDAPResult")
	res.AppendChild(ber.NewInteger(ber.ClassUniversal, ber.TypePrimitive, ber.TagEnumerated, uint64(code), "resultCode"))
	res.AppendChild(ber.NewString(ber.ClassUniversal, ber.TypePrimitive, ber.TagOctetString, "", "matchedDN"))
	res.AppendChild(ber.NewString(ber.ClassUniversal, ber.TypePrimitive, ber.TagOctetString, diag, "diagnosticMessage"))
	return res
}

func (s *fakeLDAPServer) message(msgID uint64, op *ber.Packet) *ber.Packet {
	env := ber.NewSequence("LDAPMessage")
	env.AppendChild(ber.NewInteger(ber.ClassUniversal, ber.TypePrimitive, ber.TagInteger, msgID, "messageID"))
	env.AppendChild(op)
	return env
}

func (s *fakeLDAPServer) sendMessage(conn net.Conn, msgID uint64, op *ber.Packet) {
	_, _ = conn.Write(s.message(msgID, op).Bytes())
}
