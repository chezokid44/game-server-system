package servers

import (
	"bufio"
	"os"
	"sort"
	"strings"
)

// mergeProperties sets key=value pairs in a Java-style .properties file,
// keeping every other line (and comments) as they are.
func mergeProperties(path string, values map[string]string, private bool) error {
	var lines []string
	if data, err := os.ReadFile(path); err == nil {
		lines = splitLines(string(data))
	} else if !os.IsNotExist(err) {
		return err
	}
	done := map[string]bool{}
	for i, line := range lines {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") || strings.HasPrefix(trimmed, "!") {
			continue
		}
		key, _, ok := strings.Cut(trimmed, "=")
		if !ok {
			continue
		}
		key = strings.TrimSpace(key)
		if v, want := values[key]; want {
			lines[i] = key + "=" + escapeProperty(v)
			done[key] = true
		}
	}
	for _, k := range sortedKeys(values) {
		if !done[k] {
			lines = append(lines, k+"="+escapeProperty(values[k]))
		}
	}
	return writeConfig(path, []byte(strings.Join(lines, "\n")+"\n"), private)
}

func escapeProperty(v string) string {
	r := strings.NewReplacer(`\`, `\\`, "\n", `\n`, "\r", "")
	return r.Replace(v)
}

// mergeINI sets "section.key" values in an INI file, adding sections and keys
// as needed and keeping everything else.
func mergeINI(path string, values map[string]string, private bool) error {
	var lines []string
	if data, err := os.ReadFile(path); err == nil {
		lines = splitLines(string(data))
	} else if !os.IsNotExist(err) {
		return err
	}
	// Group wanted values by section.
	want := map[string]map[string]string{}
	for k, v := range values {
		sec, key, ok := strings.Cut(k, ".")
		if !ok {
			sec, key = "", k
		}
		if want[sec] == nil {
			want[sec] = map[string]string{}
		}
		want[sec][key] = strings.ReplaceAll(v, "\n", " ")
	}
	done := map[string]map[string]bool{}
	mark := func(sec, key string) {
		if done[sec] == nil {
			done[sec] = map[string]bool{}
		}
		done[sec][key] = true
	}
	// Pass 1: replace existing keys, remember where each section ends.
	sectionEnd := map[string]int{}
	cur := ""
	sectionEnd[""] = 0
	for i, line := range lines {
		t := strings.TrimSpace(line)
		if strings.HasPrefix(t, "[") && strings.HasSuffix(t, "]") {
			cur = strings.TrimSpace(t[1 : len(t)-1])
			sectionEnd[cur] = i + 1
			continue
		}
		if t != "" && !strings.HasPrefix(t, ";") && !strings.HasPrefix(t, "#") {
			sectionEnd[cur] = i + 1
		}
		key, _, ok := strings.Cut(t, "=")
		if !ok {
			continue
		}
		key = strings.TrimSpace(key)
		if v, ok := want[cur][key]; ok {
			lines[i] = key + " = " + v
			mark(cur, key)
		}
	}
	// Pass 2: insert missing keys at the end of existing sections (from the
	// bottom up so indexes stay valid), and collect brand-new sections.
	type insert struct {
		at    int
		lines []string
	}
	var inserts []insert
	var newSections []string
	for _, sec := range sortedKeys(want) {
		var missing []string
		for _, k := range sortedKeys(want[sec]) {
			if !done[sec][k] {
				missing = append(missing, k+" = "+want[sec][k])
			}
		}
		if len(missing) == 0 {
			continue
		}
		if end, ok := sectionEnd[sec]; ok && (sec != "" || len(lines) > 0) {
			inserts = append(inserts, insert{end, missing})
		} else {
			if sec != "" {
				newSections = append(newSections, "", "["+sec+"]")
			}
			newSections = append(newSections, missing...)
		}
	}
	sort.Slice(inserts, func(i, j int) bool { return inserts[i].at > inserts[j].at })
	for _, ins := range inserts {
		tail := append([]string{}, lines[ins.at:]...)
		lines = append(append(lines[:ins.at], ins.lines...), tail...)
	}
	lines = append(lines, newSections...)
	for len(lines) > 0 && lines[0] == "" {
		lines = lines[1:]
	}
	return writeConfig(path, []byte(strings.Join(lines, "\n")+"\n"), private)
}

func splitLines(s string) []string {
	var out []string
	sc := bufio.NewScanner(strings.NewReader(s))
	sc.Buffer(make([]byte, 1024*1024), 1024*1024)
	for sc.Scan() {
		out = append(out, strings.TrimRight(sc.Text(), "\r"))
	}
	return out
}

func sortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

func writeFileAtomic(path string, data []byte) error {
	return writeFileAtomicMode(path, data, 0o644)
}

// writePrivateFile writes a file only the agent's user can read (on Windows
// the mode has no effect and the folder's permissions apply).
func writePrivateFile(path string, data []byte) error {
	return writeFileAtomicMode(path, data, 0o600)
}

func writeFileAtomicMode(path string, data []byte, perm os.FileMode) error {
	tmp := path + ".tmp"
	_ = os.Remove(tmp) // WriteFile keeps the mode of a leftover file
	if err := os.WriteFile(tmp, data, perm); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

func writeConfig(path string, data []byte, private bool) error {
	if private {
		return writePrivateFile(path, data)
	}
	return writeFileAtomic(path, data)
}
