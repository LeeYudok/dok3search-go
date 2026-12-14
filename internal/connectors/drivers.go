package connectors

import (
	"bufio"
	"bytes"
	"crypto/md5"
	"crypto/sha1"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/LeeYudok/dok3search-go/internal/domain"
)

const dbConnectTimeout = 5 * time.Second

// PostgresRowReader is a pure-Go zero-dependency PostgreSQL v3 read-only wire protocol reader.
type PostgresRowReader struct {
	addr     string
	user     string
	password string
	database string
	secrets  []string
}

// NewPostgresRowReader validates a postgres:// or postgresql:// DSN without connecting.
func NewPostgresRowReader(dsn string) (*PostgresRowReader, error) {
	trimmed := strings.TrimSpace(dsn)
	if !strings.HasPrefix(trimmed, "postgres://") && !strings.HasPrefix(trimmed, "postgresql://") {
		return nil, domain.NewError(domain.ErrKindInvalidInput, "postgres dsn must start with postgres:// or postgresql://")
	}
	u, err := url.Parse(trimmed)
	if err != nil {
		return nil, domain.NewError(domain.ErrKindInvalidInput, "invalid postgres dsn")
	}
	host := u.Hostname()
	if host == "" {
		return nil, domain.NewError(domain.ErrKindInvalidInput, "postgres dsn missing host")
	}
	port := u.Port()
	if port == "" {
		port = "5432"
	}
	user := ""
	pass := ""
	if u.User != nil {
		user = u.User.Username()
		pass, _ = u.User.Password()
	}
	dbName := strings.TrimPrefix(u.Path, "/")
	var secrets []string
	if pass != "" {
		secrets = append(secrets, pass)
	}
	return &PostgresRowReader{
		addr:     net.JoinHostPort(host, port),
		user:     user,
		password: pass,
		database: dbName,
		secrets:  secrets,
	}, nil
}

// QueryRows connects, authenticates (trust/cleartext/MD5), executes inside BEGIN READ ONLY, and returns rows.
func (p *PostgresRowReader) QueryRows(sqlStr string, params []DbParam) ([]DbRow, error) {
	conn, err := net.DialTimeout("tcp", p.addr, dbConnectTimeout)
	if err != nil {
		return nil, domain.NewError(domain.ErrKindStorage, RedactSecrets("postgres connect failed: "+err.Error(), p.secrets))
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(15 * time.Second))

	br := bufio.NewReader(conn)
	if err := p.pgStartup(conn, br); err != nil {
		return nil, domain.NewError(domain.ErrKindStorage, RedactSecrets(err.Error(), p.secrets))
	}

	if _, err := pgSimpleQuery(conn, br, "BEGIN READ ONLY"); err != nil {
		return nil, domain.NewError(domain.ErrKindStorage, RedactSecrets("postgres begin read-only failed: "+err.Error(), p.secrets))
	}
	finalSQL := interpolatePostgresParams(sqlStr, params)
	rows, qErr := pgSimpleQuery(conn, br, finalSQL)
	_, _ = pgSimpleQuery(conn, br, "ROLLBACK")
	// Send Terminate ('X').
	_, _ = conn.Write([]byte{'X', 0, 0, 0, 4})
	if qErr != nil {
		return nil, domain.NewError(domain.ErrKindStorage, RedactSecrets("postgres query failed: "+qErr.Error(), p.secrets))
	}
	return rows, nil
}

func (p *PostgresRowReader) pgStartup(conn net.Conn, br *bufio.Reader) error {
	var body bytes.Buffer
	_ = binary.Write(&body, binary.BigEndian, uint32(196608)) // Protocol 3.0
	body.WriteString("user\x00" + p.user + "\x00")
	if p.database != "" {
		body.WriteString("database\x00" + p.database + "\x00")
	}
	body.WriteByte(0)

	var pkt bytes.Buffer
	_ = binary.Write(&pkt, binary.BigEndian, uint32(body.Len()+4))
	pkt.Write(body.Bytes())
	if _, err := conn.Write(pkt.Bytes()); err != nil {
		return err
	}

	for {
		msgType, payload, err := readPGMsg(br)
		if err != nil {
			return err
		}
		switch msgType {
		case 'R':
			if len(payload) < 4 {
				return fmt.Errorf("postgres invalid auth message")
			}
			authType := binary.BigEndian.Uint32(payload[:4])
			switch authType {
			case 0: // AuthenticationOk
			case 3: // CleartextPassword
				if err := writePGMsg(conn, 'p', append([]byte(p.password), 0)); err != nil {
					return err
				}
			case 5: // MD5Password
				if len(payload) < 8 {
					return fmt.Errorf("postgres missing md5 salt")
				}
				salt := payload[4:8]
				inner := md5.Sum([]byte(p.password + p.user))
				innerHex := hex.EncodeToString(inner[:])
				outer := md5.Sum(append([]byte(innerHex), salt...))
				resp := "md5" + hex.EncodeToString(outer[:])
				if err := writePGMsg(conn, 'p', append([]byte(resp), 0)); err != nil {
					return err
				}
			default:
				return fmt.Errorf("unsupported postgres auth type %d", authType)
			}
		case 'Z': // ReadyForQuery
			return nil
		case 'E':
			return fmt.Errorf("postgres error: %s", parsePGError(payload))
		}
	}
}

func pgSimpleQuery(conn net.Conn, br *bufio.Reader, query string) ([]DbRow, error) {
	if err := writePGMsg(conn, 'Q', append([]byte(query), 0)); err != nil {
		return nil, err
	}
	var colNames []string
	var rows []DbRow
	for {
		msgType, payload, err := readPGMsg(br)
		if err != nil {
			return nil, err
		}
		switch msgType {
		case 'T': // RowDescription
			colNames = parsePGRowDesc(payload)
		case 'D': // DataRow
			rows = append(rows, parsePGDataRow(payload, colNames))
		case 'E':
			errMsg := parsePGError(payload)
			// Drain until ReadyForQuery.
			for {
				mt, _, rerr := readPGMsg(br)
				if rerr != nil || mt == 'Z' {
					break
				}
			}
			return nil, fmt.Errorf("%s", errMsg)
		case 'Z':
			return rows, nil
		}
	}
}

func writePGMsg(w io.Writer, msgType byte, payload []byte) error {
	var hdr [5]byte
	hdr[0] = msgType
	binary.BigEndian.PutUint32(hdr[1:], uint32(len(payload)+4))
	if _, err := w.Write(hdr[:]); err != nil {
		return err
	}
	_, err := w.Write(payload)
	return err
}

func readPGMsg(br *bufio.Reader) (byte, []byte, error) {
	var hdr [5]byte
	if _, err := io.ReadFull(br, hdr[:]); err != nil {
		return 0, nil, err
	}
	length := binary.BigEndian.Uint32(hdr[1:])
	if length < 4 || length > 64<<20 {
		return 0, nil, fmt.Errorf("invalid postgres message length %d", length)
	}
	payload := make([]byte, length-4)
	if _, err := io.ReadFull(br, payload); err != nil {
		return 0, nil, err
	}
	return hdr[0], payload, nil
}

func parsePGRowDesc(payload []byte) []string {
	if len(payload) < 2 {
		return nil
	}
	n := int(binary.BigEndian.Uint16(payload[:2]))
	pos := 2
	cols := make([]string, 0, n)
	for range n {
		end := bytes.IndexByte(payload[pos:], 0)
		if end < 0 {
			break
		}
		cols = append(cols, string(payload[pos:pos+end]))
		pos += end + 1 + 18 // 18 bytes of fixed column metadata
		if pos > len(payload) {
			break
		}
	}
	return cols
}

func parsePGDataRow(payload []byte, cols []string) DbRow {
	row := DbRow{Columns: make(map[string]*string, len(cols))}
	if len(payload) < 2 {
		return row
	}
	n := int(binary.BigEndian.Uint16(payload[:2]))
	pos := 2
	for i := range n {
		if pos+4 > len(payload) {
			break
		}
		flen := int32(binary.BigEndian.Uint32(payload[pos : pos+4]))
		pos += 4
		colName := fmt.Sprintf("col_%d", i)
		if i < len(cols) {
			colName = cols[i]
		}
		if flen < 0 {
			row.Columns[colName] = nil
			continue
		}
		if pos+int(flen) > len(payload) {
			break
		}
		val := string(payload[pos : pos+int(flen)])
		pos += int(flen)
		row.Columns[colName] = &val
	}
	return row
}

func parsePGError(payload []byte) string {
	pos := 0
	for pos < len(payload) {
		fieldType := payload[pos]
		pos++
		if fieldType == 0 {
			break
		}
		end := bytes.IndexByte(payload[pos:], 0)
		if end < 0 {
			break
		}
		if fieldType == 'M' {
			return string(payload[pos : pos+end])
		}
		pos += end + 1
	}
	return "unknown postgres error"
}

func interpolatePostgresParams(sqlStr string, params []DbParam) string {
	out := sqlStr
	for i := len(params); i >= 1; i-- {
		ph := fmt.Sprintf("$%d", i)
		out = strings.ReplaceAll(out, ph, formatSQLLiteral(params[i-1]))
	}
	return out
}

func interpolateQuestionParams(sqlStr string, params []DbParam) string {
	var b strings.Builder
	pIdx := 0
	for i := range len(sqlStr) {
		if sqlStr[i] == '?' && pIdx < len(params) {
			b.WriteString(formatSQLLiteral(params[pIdx]))
			pIdx++
			continue
		}
		b.WriteByte(sqlStr[i])
	}
	return b.String()
}

func formatSQLLiteral(p DbParam) string {
	if p.IsInt {
		return strconv.FormatInt(p.IntVal, 10)
	}
	return "'" + strings.ReplaceAll(p.TextVal, "'", "''") + "'"
}

// MySQLRowReader is a pure-Go zero-dependency MySQL/MariaDB read-only wire protocol reader.
type MySQLRowReader struct {
	addr     string
	user     string
	password string
	database string
	secrets  []string
}

// NewMySQLRowReader validates a mysql:// DSN without connecting.
func NewMySQLRowReader(dsn string) (*MySQLRowReader, error) {
	trimmed := strings.TrimSpace(dsn)
	if !strings.HasPrefix(trimmed, "mysql://") {
		return nil, domain.NewError(domain.ErrKindInvalidInput, "mysql dsn must start with mysql://")
	}
	u, err := url.Parse(trimmed)
	if err != nil {
		return nil, domain.NewError(domain.ErrKindInvalidInput, "invalid mysql dsn")
	}
	host := u.Hostname()
	if host == "" {
		return nil, domain.NewError(domain.ErrKindInvalidInput, "mysql dsn missing host")
	}
	port := u.Port()
	if port == "" {
		port = "3306"
	}
	user := ""
	pass := ""
	if u.User != nil {
		user = u.User.Username()
		pass, _ = u.User.Password()
	}
	dbName := strings.TrimPrefix(u.Path, "/")
	var secrets []string
	if pass != "" {
		secrets = append(secrets, pass)
	}
	return &MySQLRowReader{
		addr:     net.JoinHostPort(host, port),
		user:     user,
		password: pass,
		database: dbName,
		secrets:  secrets,
	}, nil
}

// QueryRows connects, completes HandshakeV10 + mysql_native_password, executes read-only query, and returns rows.
func (m *MySQLRowReader) QueryRows(sqlStr string, params []DbParam) ([]DbRow, error) {
	conn, err := net.DialTimeout("tcp", m.addr, dbConnectTimeout)
	if err != nil {
		return nil, domain.NewError(domain.ErrKindStorage, RedactSecrets("mysql connect failed: "+err.Error(), m.secrets))
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(15 * time.Second))

	br := bufio.NewReader(conn)
	if err := m.mysqlHandshake(conn, br); err != nil {
		return nil, domain.NewError(domain.ErrKindStorage, RedactSecrets(err.Error(), m.secrets))
	}
	finalSQL := interpolateQuestionParams(sqlStr, params)
	rows, err := mysqlQuery(conn, br, finalSQL)
	// COM_QUIT
	_ = writeMySQLPacket(conn, 0, []byte{0x01})
	if err != nil {
		return nil, domain.NewError(domain.ErrKindStorage, RedactSecrets("mysql query failed: "+err.Error(), m.secrets))
	}
	return rows, nil
}

func (m *MySQLRowReader) mysqlHandshake(conn net.Conn, br *bufio.Reader) error {
	payload, seq, err := readMySQLPacket(br)
	if err != nil {
		return err
	}
	if len(payload) < 10 || payload[0] != 10 {
		return fmt.Errorf("mysql unsupported handshake version")
	}
	// Skip version string (NUL-terminated) + 4-byte conn id.
	verEnd := bytes.IndexByte(payload[1:], 0)
	if verEnd < 0 {
		return fmt.Errorf("mysql malformed handshake")
	}
	pos := 1 + verEnd + 1 + 4
	if pos+8 > len(payload) {
		return fmt.Errorf("mysql truncated auth scramble")
	}
	scramble := append([]byte(nil), payload[pos:pos+8]...)
	pos += 9 // 8 bytes + filler
	if pos+18 < len(payload) {
		pos += 18
		end := bytes.IndexByte(payload[pos:], 0)
		if end > 0 && end <= 13 {
			scramble = append(scramble, payload[pos:pos+end]...)
		}
	}

	var resp bytes.Buffer
	clientFlags := uint32(0x00000200 | 0x00008000 | 0x00000008) // PROTOCOL_41 | SECURE_CONNECTION | CONNECT_WITH_DB
	if m.database == "" {
		clientFlags &^= 0x00000008
	}
	_ = binary.Write(&resp, binary.LittleEndian, clientFlags)
	_ = binary.Write(&resp, binary.LittleEndian, uint32(16<<20)) // max packet
	resp.WriteByte(45)                                           // utf8mb4
	resp.Write(make([]byte, 23))
	resp.WriteString(m.user)
	resp.WriteByte(0)
	if m.password == "" {
		resp.WriteByte(0)
	} else {
		authData := mysqlNativePassword(m.password, scramble)
		resp.WriteByte(byte(len(authData)))
		resp.Write(authData)
	}
	if m.database != "" {
		resp.WriteString(m.database)
		resp.WriteByte(0)
	}

	if err := writeMySQLPacket(conn, seq+1, resp.Bytes()); err != nil {
		return err
	}
	ack, _, err := readMySQLPacket(br)
	if err != nil {
		return err
	}
	if len(ack) > 0 && ack[0] == 0xFF {
		return fmt.Errorf("mysql auth error: %s", string(ack[min(9, len(ack)):]))
	}
	return nil
}

func mysqlNativePassword(password string, scramble []byte) []byte {
	s1 := sha1.Sum([]byte(password))
	s2 := sha1.Sum(s1[:])
	h := sha1.New()
	h.Write(scramble)
	h.Write(s2[:])
	s3 := h.Sum(nil)
	out := make([]byte, len(s1))
	for i := range s1 {
		out[i] = s1[i] ^ s3[i]
	}
	return out
}

func mysqlQuery(conn net.Conn, br *bufio.Reader, query string) ([]DbRow, error) {
	pkt := append([]byte{0x03}, []byte(query)...)
	if err := writeMySQLPacket(conn, 0, pkt); err != nil {
		return nil, err
	}
	first, _, err := readMySQLPacket(br)
	if err != nil {
		return nil, err
	}
	if len(first) == 0 || first[0] == 0x00 {
		return nil, nil
	}
	if first[0] == 0xFF {
		return nil, fmt.Errorf("%s", string(first[min(9, len(first)):]))
	}
	colCount, _ := readMySQLLenEnc(first)
	cols := make([]string, colCount)
	for i := range int(colCount) {
		colPkt, _, err := readMySQLPacket(br)
		if err != nil {
			return nil, err
		}
		cols[i] = parseMySQLColumnName(colPkt, i)
	}
	// Read EOF packet after column definitions.
	if _, _, err := readMySQLPacket(br); err != nil {
		return nil, err
	}
	var rows []DbRow
	for {
		rowPkt, _, err := readMySQLPacket(br)
		if err != nil {
			return nil, err
		}
		if len(rowPkt) > 0 && rowPkt[0] == 0xFE && len(rowPkt) < 9 {
			break
		}
		if len(rowPkt) > 0 && rowPkt[0] == 0xFF {
			return nil, fmt.Errorf("%s", string(rowPkt[min(9, len(rowPkt)):]))
		}
		rows = append(rows, parseMySQLTextRow(rowPkt, cols))
	}
	return rows, nil
}

func readMySQLPacket(br *bufio.Reader) ([]byte, byte, error) {
	var hdr [4]byte
	if _, err := io.ReadFull(br, hdr[:]); err != nil {
		return nil, 0, err
	}
	length := int(hdr[0]) | int(hdr[1])<<8 | int(hdr[2])<<16
	payload := make([]byte, length)
	if _, err := io.ReadFull(br, payload); err != nil {
		return nil, 0, err
	}
	return payload, hdr[3], nil
}

func writeMySQLPacket(w io.Writer, seq byte, payload []byte) error {
	l := len(payload)
	hdr := [4]byte{byte(l), byte(l >> 8), byte(l >> 16), seq}
	if _, err := w.Write(hdr[:]); err != nil {
		return err
	}
	_, err := w.Write(payload)
	return err
}

func readMySQLLenEnc(b []byte) (uint64, int) {
	if len(b) == 0 {
		return 0, 0
	}
	switch b[0] {
	case 0xFC:
		if len(b) >= 3 {
			return uint64(binary.LittleEndian.Uint16(b[1:3])), 3
		}
	case 0xFD:
		if len(b) >= 4 {
			return uint64(b[1]) | uint64(b[2])<<8 | uint64(b[3])<<16, 4
		}
	case 0xFE:
		if len(b) >= 9 {
			return binary.LittleEndian.Uint64(b[1:9]), 9
		}
	default:
		return uint64(b[0]), 1
	}
	return 0, 1
}

func parseMySQLColumnName(pkt []byte, idx int) string {
	pos := 0
	// catalog, schema, table, org_table, name (5th length-encoded string)
	for field := range 5 {
		l, n := readMySQLLenEnc(pkt[pos:])
		pos += n
		if pos+int(l) > len(pkt) {
			return fmt.Sprintf("col_%d", idx)
		}
		if field == 4 {
			return string(pkt[pos : pos+int(l)])
		}
		pos += int(l)
	}
	return fmt.Sprintf("col_%d", idx)
}

func parseMySQLTextRow(pkt []byte, cols []string) DbRow {
	row := DbRow{Columns: make(map[string]*string, len(cols))}
	pos := 0
	for i, col := range cols {
		if pos >= len(pkt) {
			break
		}
		if pkt[pos] == 0xFB {
			row.Columns[col] = nil
			pos++
			continue
		}
		l, n := readMySQLLenEnc(pkt[pos:])
		pos += n
		if pos+int(l) > len(pkt) {
			break
		}
		v := string(pkt[pos : pos+int(l)])
		pos += int(l)
		row.Columns[col] = &v
		_ = i
	}
	return row
}

// SQLiteCLIRowReader reads a SQLite database read-only via the sqlite3 CLI (`-readonly -json`).
type SQLiteCLIRowReader struct {
	dbPath string
	runner CommandRunner
}

// NewSQLiteCLIRowReader constructs a read-only SQLite reader backed by sqlite3 CLI.
func NewSQLiteCLIRowReader(dbPath string, runner CommandRunner) *SQLiteCLIRowReader {
	if runner == nil {
		runner = StdCommandRunner{}
	}
	return &SQLiteCLIRowReader{dbPath: dbPath, runner: runner}
}

// QueryRows runs sqlite3 -readonly -json and decodes rows into DbRow.
func (s *SQLiteCLIRowReader) QueryRows(sqlStr string, params []DbParam) ([]DbRow, error) {
	finalSQL := interpolateQuestionParams(sqlStr, params)
	out, err := s.runner.Run("sqlite3", []string{"-readonly", "-json", s.dbPath, finalSQL}, ".")
	if err != nil {
		return nil, domain.WrapError(domain.ErrKindStorage, "sqlite3 exec failed", err)
	}
	if out.ExitCode != 0 {
		return nil, domain.NewError(domain.ErrKindStorage, "sqlite3 query failed: "+strings.TrimSpace(out.Stderr))
	}
	trimmed := bytes.TrimSpace(out.Stdout)
	if len(trimmed) == 0 {
		return nil, nil
	}
	var rawRows []map[string]json.RawMessage
	if err := json.Unmarshal(trimmed, &rawRows); err != nil {
		return nil, domain.WrapError(domain.ErrKindStorage, "decode sqlite3 json output", err)
	}
	rows := make([]DbRow, 0, len(rawRows))
	for _, rr := range rawRows {
		row := DbRow{Columns: make(map[string]*string, len(rr))}
		for k, v := range rr {
			vt := bytes.TrimSpace(v)
			if len(vt) == 0 || bytes.Equal(vt, []byte("null")) {
				row.Columns[k] = nil
				continue
			}
			var strVal string
			if err := json.Unmarshal(vt, &strVal); err == nil {
				val := strVal
				row.Columns[k] = &val
			} else {
				val := string(vt)
				row.Columns[k] = &val
			}
		}
		rows = append(rows, row)
	}
	return rows, nil
}
