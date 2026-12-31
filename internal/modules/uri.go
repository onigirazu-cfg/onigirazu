package modules

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"

	sshpkg "github.com/onigirazu-cfg/onigirazu/internal/ssh"
	"github.com/onigirazu-cfg/onigirazu/pkg/types"
)

// URIModule makes HTTP/HTTPS requests to web services and APIs
type URIModule struct {
	*BaseModule
}

// NewURIModule creates a new uri module
func NewURIModule() *URIModule {
	return &URIModule{
		BaseModule: NewBaseModule("uri"),
	}
}

func (m *URIModule) GetDescription() string {
	return "Make HTTP/HTTPS requests to web services and APIs"
}

func (m *URIModule) Execute(ctx context.Context, host types.Host, args map[string]interface{}) (types.TaskResult, error) {
	startTime := time.Now()

	result := types.TaskResult{
		TaskName:  taskName(args),
		Host:      host.Name,
		Module:    m.name,
		Timestamp: startTime,
		Success:   true,
		Changed:   false,
		Output:    make(map[string]interface{}),
	}

	// Get parameters
	url := ""
	if urlVal, exists := args["url"]; exists {
		if urlStr, ok := urlVal.(string); ok {
			url = urlStr
		}
	}

	if url == "" {
		result.Success = false
		result.Error = "'url' parameter is required"
		result.Duration = time.Since(startTime)
		return result, nil
	}

	method := "GET"
	if methodVal, exists := args["method"]; exists {
		if methodStr, ok := methodVal.(string); ok {
			method = strings.ToUpper(methodStr)
		}
	}

	body := ""
	if bodyVal, exists := args["body"]; exists {
		switch v := bodyVal.(type) {
		case string:
			body = v
		case map[string]interface{}:
			jsonData, _ := json.Marshal(v)
			body = string(jsonData)
		}
	}

	bodyFormat := "raw"
	if formatVal, exists := args["body_format"]; exists {
		if formatStr, ok := formatVal.(string); ok {
			bodyFormat = formatStr
		}
	}

	// Parse headers
	headers := make(map[string]string)
	if headersVal, exists := args["headers"]; exists {
		if headerMap, ok := headersVal.(map[string]interface{}); ok {
			for k, v := range headerMap {
				headers[k] = fmt.Sprintf("%v", v)
			}
		}
	}

	// Basic auth
	username := ""
	if userVal, exists := args["user"]; exists {
		if userStr, ok := userVal.(string); ok {
			username = userStr
		}
	}

	password := ""
	if passVal, exists := args["password"]; exists {
		if passStr, ok := passVal.(string); ok {
			password = passStr
		}
	}

	// Expected status codes
	statusCodes := []int{200}
	if statusVal, ok := args["status_code"]; ok {
		switch v := statusVal.(type) {
		case []interface{}:
			statusCodes = []int{}
			for _, code := range v {
				if codeInt, codeOk := toInt(code); codeOk {
					statusCodes = append(statusCodes, codeInt)
				}
			}
		default:
			if c, ok := toInt(v); ok {
				statusCodes = []int{c}
			}
		}
	}

	// Note: validateCerts is parsed but Go's net/http handles SSL verification by default
	// This parameter is kept for Ansible compatibility
	// Parameter is accepted for compatibility, SSL validation is handled by Go's standard library

	timeout := getIntArg(args, "timeout", 30)

	if body != "" {
		if bodyFormat == "json" {
			headers["Content-Type"] = "application/json"
		} else if bodyFormat == "form-urlencoded" {
			headers["Content-Type"] = "application/x-www-form-urlencoded"
		}
	}

	// The request is made from the target host with curl, like Ansible's uri
	curl := []string{"curl", "-sS", "-X", shellQuote(method), "--max-time", fmt.Sprint(timeout),
		"-o", `"$b"`, "-D", `"$h"`, "-w", "'%{http_code}'"}
	for key, value := range headers {
		curl = append(curl, "-H", shellQuote(key+": "+value))
	}
	credFile := ""
	if username != "" {
		// Credentials go through a 0600 file, never the command line (ps)
		credFile = remoteTempName(".onigirazu-uri-", "")
		cfg := fmt.Sprintf("user = \"%s:%s\"\n", curlConfigEscape(username), curlConfigEscape(password))
		if err := putPrivateFile(ctx, host, credFile, []byte(cfg)); err != nil {
			result.Success = false
			result.Error = fmt.Sprintf("failed to prepare credentials: %v", err)
			result.Duration = time.Since(startTime)
			return result, nil
		}
		curl = append(curl, "-K", shellQuote(credFile))
	}
	input := ""
	if body != "" {
		curl = append(curl, "--data-binary", "@-")
		input = "printf '%s' " + shellQuote(body) + " | "
	}
	validateCerts := getBoolArg(args, "validate_certs", true)
	if !validateCerts {
		curl = append(curl, "-k")
	}
	curl = append(curl, shellQuote(url))
	// without curl the request goes through the host's Python, as Ansible's
	// uri does; it reads its parameters from a JSON file
	pyParams, _ := json.Marshal(map[string]interface{}{"url": url, "method": method, "headers": headers,
		"timeout": timeout, "cred": credFile, "body": body != "", "validate": validateCerts})
	// the parameters go through a 0600 file like the credentials, not the
	// command line
	paramsFile := remoteTempName(".onigirazu-uri-p-", "")
	if err := putPrivateFile(ctx, host, paramsFile, pyParams); err != nil {
		result.Success = false
		result.Error = fmt.Sprintf("failed to prepare the request: %v", err)
		result.Duration = time.Since(startTime)
		return result, nil
	}
	// the body reaches curl or Python on stdin, piped into the whole block
	script := fmt.Sprintf(`b=$(mktemp); h=$(mktemp); trap 'rm -f "$b" "$h" %s %s' EXIT
%s{ if command -v curl >/dev/null 2>&1; then
code=$(%s) || exit $?
printf '%%s\n' "$code"; base64 < "$h" | tr -d '\n'; echo; base64 < "$b" | tr -d '\n'
else
py=$(command -v python3 || command -v python) || { echo "uri needs curl or python3 on the host" >&2; exit 127; }
"$py" -c %s %s
fi; }`,
		shellQuote(credFile), shellQuote(paramsFile), input, strings.Join(curl, " "),
		shellQuote(uriPython), shellQuote(paramsFile))
	out, err := runShellOnHost(ctx, host, args, script)
	if err != nil {
		result.Success = false
		result.Error = fmt.Sprintf("HTTP request failed: %v", err)
		result.Duration = time.Since(startTime)
		return result, nil
	}
	lines := strings.SplitN(strings.TrimRight(out, "\n"), "\n", 3)
	for len(lines) < 3 {
		lines = append(lines, "")
	}
	statusCode, _ := strconv.Atoi(strings.TrimSpace(lines[0]))
	rawHeaders, _ := base64.StdEncoding.DecodeString(strings.TrimSpace(lines[1]))
	respBody, _ := base64.StdEncoding.DecodeString(strings.TrimSpace(lines[2]))

	// Check status code
	statusOk := false
	for _, code := range statusCodes {
		if statusCode == code {
			statusOk = true
			break
		}
	}

	if !statusOk {
		result.Success = false
		result.Error = fmt.Sprintf("unexpected HTTP status %d", statusCode)
	}

	// Try to parse JSON response
	var jsonResp interface{}
	if err := json.Unmarshal(respBody, &jsonResp); err == nil {
		result.Output["json"] = jsonResp
	}

	// Header lines of the (last) response
	respHeaders := make(map[string]string)
	for _, line := range strings.Split(string(rawHeaders), "\n") {
		if k, v, ok := strings.Cut(strings.TrimRight(line, "\r"), ":"); ok && !strings.HasPrefix(k, "HTTP/") {
			respHeaders[http.CanonicalHeaderKey(strings.TrimSpace(k))] = strings.TrimSpace(v)
		}
	}

	result.Output["status"] = statusCode
	result.Output["url"] = url
	result.Output["text"] = string(respBody)
	if getBoolArg(args, "return_content", false) {
		result.Output["content"] = string(respBody)
	}
	result.Output["headers"] = respHeaders
	result.Output["elapsed"] = time.Since(startTime).Seconds()

	result.Duration = time.Since(startTime)
	return result, nil
}

func (m *URIModule) Validate(args map[string]interface{}) error {
	if err := m.BaseModule.Validate(args); err != nil {
		return err
	}

	if _, exists := args["url"]; !exists {
		return fmt.Errorf("uri module requires 'url' parameter")
	}

	return nil
}

// uriPython makes the request with urllib when the host has no curl and
// prints what the curl branch prints: status, base64 headers, base64 body.
// Credentials come from the same 0600 file as for curl.
const uriPython = `import sys, json, base64, re, ssl, urllib.request, urllib.error
p = json.load(open(sys.argv[1]))
data = sys.stdin.buffer.read() if p["body"] else None
req = urllib.request.Request(p["url"], data=data, method=p["method"])
for k, v in p["headers"].items():
    req.add_header(k, v)
if p["cred"]:
    m = re.search(r'user = "((?:[^"\\]|\\.)*)"', open(p["cred"]).read())
    up = re.sub(r'\\(.)', r'\1', m.group(1))
    req.add_header("Authorization", "Basic " + base64.b64encode(up.encode()).decode())
ctx = None if p["validate"] else ssl._create_unverified_context()
try:
    r = urllib.request.urlopen(req, timeout=p["timeout"], context=ctx)
    code, hdr, body = r.status, str(r.headers), r.read()
except urllib.error.HTTPError as e:
    code, hdr, body = e.code, str(e.headers), e.read()
print(code)
print(base64.b64encode(hdr.encode()).decode())
print(base64.b64encode(body).decode())
`

// curlConfigEscape escapes a value for a double-quoted curl config string
func curlConfigEscape(s string) string {
	return strings.NewReplacer(`\`, `\\`, `"`, `\"`).Replace(s)
}

// putPrivateFile creates a 0600 file on the host without passing its content
// on a command line: SFTP for remote hosts, the local filesystem otherwise
func putPrivateFile(ctx context.Context, host types.Host, path string, data []byte) error {
	if inContainer(host) {
		return putContainerFile(ctx, host, path, data, 0600)
	}
	if sshpkg.IsLocal(host) {
		return os.WriteFile(path, data, 0600)
	}
	pool := sshpkg.GetGlobalPool()
	client, err := pool.GetConnectionContext(ctx, host)
	if err != nil {
		return err
	}
	defer pool.ReleaseConnection(host)
	return client.WriteFile(path, data, 0600)
}
