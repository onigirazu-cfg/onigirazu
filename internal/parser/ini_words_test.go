package parser

import (
	"fmt"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestIniWords(t *testing.T) {
	for _, tc := range []struct {
		line string
		want []string
	}{
		{`x=a#b y=1`, []string{"x=a"}},
		{`x="a"#note y=1`, []string{"x=a"}},
		{`x="a # b" # c y=2`, []string{"x=a # b"}},
		{`x='a b' y=2`, []string{"x=a b", "y=2"}},
		{`x="a \"q\" \d"`, []string{`x=a "q" \d`}},
		{`x=CORP\admin`, []string{"x=CORPadmin"}},
		{`x="CORP\admin" y='CORP\admin'`, []string{`x=CORP\admin`, `y=CORP\admin`}},
		{`x='' y=1`, []string{"x=", "y=1"}},
		{`x=a'b c'd`, []string{"x=ab cd"}},
		{`"x=1 2" y=3`, []string{"x=1 2", "y=3"}},
		{`x=a\ b`, []string{"x=a b"}},
		{`x='a'\''b'`, []string{"x=a'b"}},
		{`"app" x=1`, []string{"app", "x=1"}},
		{`app#note x=1`, []string{"app"}},
		{"app\tx=東京\u00a0été\ry=1\nz=2", []string{"app", "x=東京\u00a0été", "y=1", "z=2"}},
		{`'' x="a\\b" y=\#`, []string{"", `x=a\b`, "y=#"}},
	} {
		got, ok := iniWords(tc.line)
		require.True(t, ok, tc.line)
		require.Equal(t, tc.want, got, tc.line)
	}
	for _, line := range []string{`x='a`, `x="a`, `x=a\`} {
		_, ok := iniWords(line)
		require.False(t, ok, line)
	}
}

type iniWarningLog struct {
	testLogger
	warnings []string
}

func (l *iniWarningLog) Warn(format string, args ...interface{}) {
	l.warnings = append(l.warnings, fmt.Sprintf(format, args...))
}

func TestIniQuotedHostLines(t *testing.T) {
	log := &iniWarningLog{}
	p := NewInventoryParser(log)
	inv, err := p.parseIniInventory([]byte(`[web]
"app" ansible_host="192.0.2.1" ansible_password='a#b' label=" a b " n=2
[db]
"deploy@app:2201" ansible_port="2222"#note ansible_user=ignored
`))
	require.NoError(t, err)
	for _, group := range []string{"web", "db"} {
		h := inv.Groups[group].Hosts["app"]
		require.NotNil(t, h)
		require.Equal(t, "deploy", h.User)
		require.Equal(t, "192.0.2.1", h.Address)
		require.Equal(t, 2222, h.Port)
		require.Equal(t, "a#b", h.Password)
		require.Equal(t, " a b ", h.Vars["label"])
		require.Equal(t, "2", h.Vars["n"])
	}
	require.Len(t, log.warnings, 1)
	require.Contains(t, log.warnings[0], "line 4")
	require.NotContains(t, log.warnings[0], "2222")
}

func TestIniHostEscapesAndFallback(t *testing.T) {
	log := &iniWarningLog{}
	p := NewInventoryParser(log)
	h := p.parseIniHostLine(`app ansible_user=\'deploy x=a\ b#tail`, 7)
	require.Equal(t, "'deploy", h.HostLine["ansible_user"])
	require.Equal(t, "a b", h.Vars["x"])
	require.Len(t, log.warnings, 1)
	require.Contains(t, log.warnings[0], "line 7")
	require.NotContains(t, log.warnings[0], "deploy")
	require.Contains(t, log.warnings[0], "backslash")
	require.Contains(t, log.warnings[0], "#")
	require.Contains(t, log.warnings[0], "quote the value")

	h = p.parseIniHostLine(`app note=it's ansible_user=deploy # ansible_user=ignored`, 8)
	require.Equal(t, "deploy", h.HostLine["ansible_user"])
	require.Equal(t, "it's", h.Vars["note"])
	h = p.parseIniHostLine(`app ansible_user='own' x=a\`, 9)
	require.Equal(t, "'own'", h.User)
	require.NotContains(t, h.HostLine, "ansible_user")
	require.Len(t, log.warnings, 1)
}
