package main

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"math/big"
	"os"
	"sort"
	"strings"
	"unicode/utf8"
)

const allContainersOption = "(all containers)"

// fetchEnvTarget loads the pod or workload spec behind the selected resource.
// For a Service it prefers a running pod matching the selector and falls back
// to a matching Deployment or StatefulSet when no pods exist.
func (s scope) fetchEnvTarget(k kind, it item) (*envTarget, error) {
	switch {
	case k.workload():
		o, err := s.out("get", k.res, it.name, "-o", "json")
		if err != nil {
			return nil, err
		}
		var obj kubeWorkloadObj
		if err := json.Unmarshal([]byte(o), &obj); err != nil {
			return nil, err
		}
		meta := obj.Spec.Template.Metadata
		if meta.Namespace == "" {
			meta.Namespace = obj.Metadata.Namespace
		}
		tgt := &envTarget{
			itemName: it.name,
			source:   target(k, it),
			isPod:    false,
			meta:     meta,
			podSpec:  obj.Spec.Template.Spec,
		}
		if len(tgt.podSpec.Containers) == 0 {
			return nil, fmt.Errorf("%s has no containers", tgt.source)
		}
		return tgt, nil

	case k.res == "pod":
		o, err := s.out("get", "pod", it.name, "-o", "json")
		if err != nil {
			return nil, err
		}
		var obj kubePodObj
		if err := json.Unmarshal([]byte(o), &obj); err != nil {
			return nil, err
		}
		tgt := &envTarget{
			itemName:  it.name,
			source:    target(k, it),
			isPod:     true,
			meta:      obj.Metadata,
			podSpec:   obj.Spec,
			podStatus: obj.Status,
		}
		if len(tgt.podSpec.Containers) == 0 {
			return nil, fmt.Errorf("%s has no containers", tgt.source)
		}
		return tgt, nil

	case k.res == "svc":
		if it.selector == "" {
			return nil, fmt.Errorf("%s has no label selector, can't find its pods or workloads", it.name)
		}
		if pod, err := s.pickPodForSelector(it.selector); err == nil && pod != nil {
			tgt := &envTarget{
				itemName:  it.name,
				source:    fmt.Sprintf("svc/%s (pod/%s)", it.name, pod.Metadata.Name),
				isPod:     true,
				meta:      pod.Metadata,
				podSpec:   pod.Spec,
				podStatus: pod.Status,
			}
			if len(tgt.podSpec.Containers) == 0 {
				return nil, fmt.Errorf("%s has no containers", tgt.source)
			}
			return tgt, nil
		}
		wl, err := s.pickWorkloadForSelector(it.selector)
		if err != nil {
			return nil, err
		}
		if wl == nil {
			return nil, fmt.Errorf("no pod or workload matches service %s", it.name)
		}
		meta := wl.Spec.Template.Metadata
		if meta.Namespace == "" {
			meta.Namespace = wl.Metadata.Namespace
		}
		tgt := &envTarget{
			itemName: it.name,
			source:   fmt.Sprintf("svc/%s (%s)", it.name, wl.Metadata.Name),
			isPod:    false,
			meta:     meta,
			podSpec:  wl.Spec.Template.Spec,
		}
		if len(tgt.podSpec.Containers) == 0 {
			return nil, fmt.Errorf("%s has no containers", tgt.source)
		}
		return tgt, nil
	}
	return nil, fmt.Errorf("env export is not supported for %s", k.label)
}

func (s scope) pickPodForSelector(selector string) (*kubePodObj, error) {
	o, err := s.out("get", "pods", "-l", selector, "-o", "json")
	if err != nil {
		return nil, err
	}
	var list kubePodList
	if err := json.Unmarshal([]byte(o), &list); err != nil {
		return nil, err
	}
	if len(list.Items) == 0 {
		return nil, nil
	}
	best := &list.Items[0]
	for i := range list.Items {
		p := &list.Items[i]
		if p.Metadata.DeletionTimestamp == nil && p.Status.Phase == "Running" {
			return p, nil
		}
		if p.Metadata.DeletionTimestamp == nil && best.Metadata.DeletionTimestamp != nil {
			best = p
		}
	}
	return best, nil
}

func (s scope) pickWorkloadForSelector(selector string) (*kubeWorkloadObj, error) {
	o, err := s.out("get", "deploy,sts", "-o", "json")
	if err != nil {
		return nil, err
	}
	var list kubeWorkloadList
	if err := json.Unmarshal([]byte(o), &list); err != nil {
		return nil, err
	}
	sel := parseLabels(selector)
	for i := range list.Items {
		if labelSubset(sel, list.Items[i].Spec.Template.Metadata.Labels) {
			return &list.Items[i], nil
		}
	}
	return nil, nil
}

// resolveEnv resolves envFrom and env for one container (containerIdx >= 0) or
// all containers merged in order (containerIdx < 0).
func (s scope) resolveEnv(tgt *envTarget, containerIdx int) *envResult {
	var containers []kubeEnvContainer
	label := allContainersOption
	if containerIdx >= 0 && containerIdx < len(tgt.podSpec.Containers) {
		containers = []kubeEnvContainer{tgt.podSpec.Containers[containerIdx]}
		label = containers[0].Name
	} else {
		containers = tgt.podSpec.Containers
	}

	cmCache := map[string]*cachedEnvSource{}
	secCache := map[string]*cachedEnvSource{}

	getCM := func(name string) *cachedEnvSource {
		if c, ok := cmCache[name]; ok {
			return c
		}
		c := s.loadConfigMap(name)
		cmCache[name] = c
		return c
	}
	getSec := func(name string) *cachedEnvSource {
		if c, ok := secCache[name]; ok {
			return c
		}
		c := s.loadSecret(name)
		secCache[name] = c
		return c
	}

	vals := map[string]string{}
	var warnings []string

	for _, ctr := range containers {
		cvals := map[string]string{}

		// 1. envFrom entries are applied first, in order.
		for _, ef := range ctr.EnvFrom {
			if ef.ConfigMapRef != nil && ef.ConfigMapRef.Name != "" {
				src := getCM(ef.ConfigMapRef.Name)
				if src.err != nil {
					if !isOptional(ef.ConfigMapRef.Optional) || !src.notFound {
						warnings = append(warnings, fmt.Sprintf("envFrom configmap/%s: %s", ef.ConfigMapRef.Name, singleLine(src.err.Error())))
					}
				} else {
					applyEnvFromMap(cvals, src, ef.Prefix, "configmap/"+ef.ConfigMapRef.Name, &warnings)
				}
			}
			if ef.SecretRef != nil && ef.SecretRef.Name != "" {
				src := getSec(ef.SecretRef.Name)
				if src.err != nil {
					if !isOptional(ef.SecretRef.Optional) || !src.notFound {
						warnings = append(warnings, fmt.Sprintf("envFrom secret/%s: %s", ef.SecretRef.Name, singleLine(src.err.Error())))
					}
				} else {
					applyEnvFromMap(cvals, src, ef.Prefix, "secret/"+ef.SecretRef.Name, &warnings)
				}
			}
		}

		// 2. Explicit env entries override envFrom and earlier env entries.
		for _, e := range ctr.Env {
			if e.Name == "" {
				continue
			}
			if e.ValueFrom == nil {
				cvals[e.Name] = expandKubeEnv(e.Value, cvals)
				continue
			}
			vf := e.ValueFrom
			switch {
			case vf.ConfigMapKeyRef != nil:
				ref := vf.ConfigMapKeyRef
				src := getCM(ref.Name)
				if src.err != nil {
					if !isOptional(ref.Optional) || !src.notFound {
						warnings = append(warnings, fmt.Sprintf("%s (configmap/%s[%s]): %s", e.Name, ref.Name, ref.Key, singleLine(src.err.Error())))
					}
					continue
				}
				v, ok := src.data[ref.Key]
				if !ok {
					if !isOptional(ref.Optional) {
						warnings = append(warnings, fmt.Sprintf("%s (configmap/%s): key %q not found", e.Name, ref.Name, ref.Key))
					}
					continue
				}
				cvals[e.Name] = v

			case vf.SecretKeyRef != nil:
				ref := vf.SecretKeyRef
				src := getSec(ref.Name)
				if src.err != nil {
					if !isOptional(ref.Optional) || !src.notFound {
						warnings = append(warnings, fmt.Sprintf("%s (secret/%s[%s]): %s", e.Name, ref.Name, ref.Key, singleLine(src.err.Error())))
					}
					continue
				}
				if n, isBin := src.binary[ref.Key]; isBin {
					warnings = append(warnings, fmt.Sprintf("%s (secret/%s[%s]): skipped binary value (%d bytes)", e.Name, ref.Name, ref.Key, n))
					continue
				}
				v, ok := src.data[ref.Key]
				if !ok {
					if !isOptional(ref.Optional) {
						warnings = append(warnings, fmt.Sprintf("%s (secret/%s): key %q not found", e.Name, ref.Name, ref.Key))
					}
					continue
				}
				cvals[e.Name] = v

			case vf.FieldRef != nil:
				v, err := s.resolveFieldRef(tgt, vf.FieldRef.FieldPath)
				if err != nil {
					warnings = append(warnings, fmt.Sprintf("%s (fieldRef %s): %s", e.Name, vf.FieldRef.FieldPath, err.Error()))
					continue
				}
				cvals[e.Name] = v

			case vf.ResourceFieldRef != nil:
				v, err := resolveResourceFieldRef(tgt, ctr, vf.ResourceFieldRef)
				if err != nil {
					warnings = append(warnings, fmt.Sprintf("%s (resourceFieldRef %s): %s", e.Name, vf.ResourceFieldRef.Resource, err.Error()))
					continue
				}
				cvals[e.Name] = v
			}
		}

		for k, v := range cvals {
			vals[k] = v
		}
	}

	keys := make([]string, 0, len(vals))
	for k := range vals {
		keys = append(keys, k)
	}
	sort.Strings(keys)

	entries := make([]envEntry, 0, len(keys))
	for _, k := range keys {
		entries = append(entries, envEntry{key: k, val: vals[k]})
	}
	return &envResult{
		itemName:  tgt.itemName,
		source:    tgt.source,
		container: label,
		ctx:       s.ctx,
		ns:        s.ns,
		entries:   entries,
		warnings:  warnings,
	}
}

func applyEnvFromMap(dst map[string]string, src *cachedEnvSource, prefix, refLabel string, warnings *[]string) {
	keys := make([]string, 0, len(src.data))
	for k := range src.data {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		dst[prefix+k] = src.data[k]
	}
	if len(src.binary) > 0 {
		binKeys := make([]string, 0, len(src.binary))
		for k := range src.binary {
			binKeys = append(binKeys, k)
		}
		sort.Strings(binKeys)
		for _, k := range binKeys {
			*warnings = append(*warnings, fmt.Sprintf("%s (%s[%s]): skipped binary value (%d bytes)", prefix+k, refLabel, k, src.binary[k]))
		}
	}
}

func (s scope) loadConfigMap(name string) *cachedEnvSource {
	o, err := s.out("get", "configmap", name, "-o", "json")
	if err != nil {
		return &cachedEnvSource{err: err, notFound: isNotFoundErr(err)}
	}
	var obj kubeConfigMapObj
	if err := json.Unmarshal([]byte(o), &obj); err != nil {
		return &cachedEnvSource{err: err}
	}
	data := obj.Data
	if data == nil {
		data = map[string]string{}
	}
	return &cachedEnvSource{data: data}
}

func (s scope) loadSecret(name string) *cachedEnvSource {
	o, err := s.out("get", "secret", name, "-o", "json")
	if err != nil {
		return &cachedEnvSource{err: err, notFound: isNotFoundErr(err)}
	}
	var obj kubeSecretObj
	if err := json.Unmarshal([]byte(o), &obj); err != nil {
		return &cachedEnvSource{err: err}
	}
	data := map[string]string{}
	binary := map[string]int{}
	for k, v := range obj.Data {
		b, err := base64.StdEncoding.DecodeString(v)
		if err != nil {
			return &cachedEnvSource{err: fmt.Errorf("decoding %s: %w", k, err)}
		}
		if !utf8.Valid(b) || bytes.IndexByte(b, 0) >= 0 {
			binary[k] = len(b)
			continue
		}
		data[k] = string(b)
	}
	for k, v := range obj.StringData {
		data[k] = v
	}
	return &cachedEnvSource{data: data, binary: binary}
}

func (s scope) resolveFieldRef(tgt *envTarget, path string) (string, error) {
	switch path {
	case "metadata.namespace":
		if tgt.meta.Namespace != "" {
			return tgt.meta.Namespace, nil
		}
		return s.ns, nil
	case "spec.serviceAccountName":
		if tgt.podSpec.ServiceAccountName != "" {
			return tgt.podSpec.ServiceAccountName, nil
		}
		return "default", nil
	case "metadata.name":
		if tgt.isPod && tgt.meta.Name != "" {
			return tgt.meta.Name, nil
		}
		return "", errors.New("only available on a running pod")
	case "metadata.uid":
		if tgt.isPod && tgt.meta.UID != "" {
			return tgt.meta.UID, nil
		}
		return "", errors.New("only available on a running pod")
	case "spec.nodeName":
		if tgt.isPod && tgt.podSpec.NodeName != "" {
			return tgt.podSpec.NodeName, nil
		}
		return "", errors.New("only available on a scheduled pod")
	case "status.hostIP":
		if tgt.isPod && tgt.podStatus.HostIP != "" {
			return tgt.podStatus.HostIP, nil
		}
		return "", errors.New("only available on a running pod")
	case "status.podIP":
		if tgt.isPod && tgt.podStatus.PodIP != "" {
			return tgt.podStatus.PodIP, nil
		}
		return "", errors.New("only available on a running pod")
	case "status.podIPs":
		if tgt.isPod && len(tgt.podStatus.PodIPs) > 0 {
			ips := make([]string, 0, len(tgt.podStatus.PodIPs))
			for _, ip := range tgt.podStatus.PodIPs {
				if ip.IP != "" {
					ips = append(ips, ip.IP)
				}
			}
			if len(ips) > 0 {
				return strings.Join(ips, ","), nil
			}
		}
		return "", errors.New("only available on a running pod")
	}
	if key, ok := parseIndexedField(path, "metadata.labels"); ok {
		return tgt.meta.Labels[key], nil
	}
	if key, ok := parseIndexedField(path, "metadata.annotations"); ok {
		return tgt.meta.Annotations[key], nil
	}
	return "", errors.New("unsupported fieldPath")
}

func parseIndexedField(path, prefix string) (string, bool) {
	if !strings.HasPrefix(path, prefix+"[") || !strings.HasSuffix(path, "]") {
		return "", false
	}
	inner := path[len(prefix)+1 : len(path)-1]
	if len(inner) >= 2 && ((inner[0] == '\'' && inner[len(inner)-1] == '\'') || (inner[0] == '"' && inner[len(inner)-1] == '"')) {
		inner = inner[1 : len(inner)-1]
	}
	return inner, true
}

func resolveResourceFieldRef(tgt *envTarget, ctr kubeEnvContainer, ref *kubeResourceFieldRef) (string, error) {
	targetCtr := ctr
	if ref.ContainerName != "" && ref.ContainerName != ctr.Name {
		found := false
		for _, c := range tgt.podSpec.Containers {
			if c.Name == ref.ContainerName {
				targetCtr = c
				found = true
				break
			}
		}
		if !found {
			return "", fmt.Errorf("container %q not found", ref.ContainerName)
		}
	}

	var raw string
	switch {
	case strings.HasPrefix(ref.Resource, "limits."):
		raw = targetCtr.Resources.Limits[strings.TrimPrefix(ref.Resource, "limits.")]
	case strings.HasPrefix(ref.Resource, "requests."):
		raw = targetCtr.Resources.Requests[strings.TrimPrefix(ref.Resource, "requests.")]
	default:
		return "", errors.New("unsupported resource field")
	}
	if raw == "" {
		return "", errors.New("not set in container spec")
	}

	qty, ok := parseKubeQuantity(raw)
	if !ok {
		return raw, nil
	}
	div := big.NewRat(1, 1)
	if ref.Divisor != "" && ref.Divisor != "0" {
		if d, ok := parseKubeQuantity(ref.Divisor); ok && d.Sign() > 0 {
			div = d
		}
	}
	q := new(big.Rat).Quo(qty, div)
	num, den := q.Num(), q.Denom()
	res, rem := new(big.Int).QuoRem(num, den, new(big.Int))
	if rem.Sign() > 0 {
		res.Add(res, big.NewInt(1))
	}
	return res.String(), nil
}

var kubeQuantitySuffixes = []kubeQuantitySuffix{
	{"Ki", 1 << 10, 1},
	{"Mi", 1 << 20, 1},
	{"Gi", 1 << 30, 1},
	{"Ti", 1 << 40, 1},
	{"Pi", 1 << 50, 1},
	{"Ei", 1 << 60, 1},
	{"n", 1, 1_000_000_000},
	{"u", 1, 1_000_000},
	{"m", 1, 1_000},
	{"k", 1_000, 1},
	{"M", 1_000_000, 1},
	{"G", 1_000_000_000, 1},
	{"T", 1_000_000_000_000, 1},
	{"P", 1_000_000_000_000_000, 1},
	{"E", 1_000_000_000_000_000_000, 1},
}

func parseKubeQuantity(s string) (*big.Rat, bool) {
	s = strings.TrimSpace(s)
	if s == "" {
		return nil, false
	}
	scale := big.NewRat(1, 1)
	for _, sf := range kubeQuantitySuffixes {
		if strings.HasSuffix(s, sf.sym) {
			s = strings.TrimSuffix(s, sf.sym)
			scale = big.NewRat(sf.num, sf.den)
			break
		}
	}
	val, ok := new(big.Rat).SetString(s)
	if !ok {
		return nil, false
	}
	return val.Mul(val, scale), true
}

func expandKubeEnv(s string, vars map[string]string) string {
	if !strings.ContainsRune(s, '$') {
		return s
	}
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		if s[i] != '$' || i+1 >= len(s) {
			b.WriteByte(s[i])
			continue
		}
		if s[i+1] == '$' {
			b.WriteByte('$')
			i++
			continue
		}
		if s[i+1] == '(' {
			if end := strings.IndexByte(s[i+2:], ')'); end >= 0 {
				name := s[i+2 : i+2+end]
				if val, ok := vars[name]; ok {
					b.WriteString(val)
				} else {
					b.WriteString(s[i : i+2+end+1])
				}
				i += 2 + end
				continue
			}
		}
		b.WriteByte(s[i])
	}
	return b.String()
}

func isOptional(b *bool) bool { return b != nil && *b }

func isNotFoundErr(err error) bool {
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "notfound") || strings.Contains(msg, "not found")
}

func singleLine(s string) string {
	return strings.Join(strings.Fields(s), " ")
}

func formatDotEnv(res *envResult) string {
	var b strings.Builder
	fmt.Fprintf(&b, "# Generated by kt from %s (%s/%s)\n", res.source, res.ctx, res.ns)
	if res.container != "" {
		fmt.Fprintf(&b, "# Container: %s\n", res.container)
	}
	if len(res.warnings) > 0 {
		b.WriteString("#\n# Unresolved or skipped entries:\n")
		for _, w := range res.warnings {
			fmt.Fprintf(&b, "# - %s\n", w)
		}
	}
	b.WriteByte('\n')
	for _, e := range res.entries {
		b.WriteString(e.key)
		b.WriteByte('=')
		b.WriteString(formatDotEnvValue(cleanCertEnvValue(e.val)))
		b.WriteByte('\n')
	}
	return b.String()
}

// cleanCertEnvValue strips the human-readable OpenSSL text dump ("Certificate:\n    Data:...")
// prepended before PEM blocks, leaving only the -----BEGIN CERTIFICATE----- block(s).
func cleanCertEnvValue(s string) string {
	trimmed := strings.TrimLeft(s, " \t\r\n")
	if !strings.HasPrefix(trimmed, "Certificate:") || !strings.Contains(s, "-----BEGIN CERTIFICATE-----") {
		return s
	}
	var out bytes.Buffer
	rest := []byte(s)
	found := false
	for {
		block, next := pem.Decode(rest)
		if block == nil {
			if len(bytes.TrimSpace(rest)) != 0 {
				return s
			}
			break
		}
		if block.Type != "CERTIFICATE" {
			return s
		}
		if err := pem.Encode(&out, block); err != nil {
			return s
		}
		found = true
		rest = next
	}
	if !found {
		return s
	}
	return out.String()
}

func isSafeDotEnvValue(s string) bool {
	for _, r := range s {
		switch {
		case r >= 'a' && r <= 'z':
		case r >= 'A' && r <= 'Z':
		case r >= '0' && r <= '9':
		case strings.ContainsRune("_./:@+,-", r):
		default:
			return false
		}
	}
	return true
}

func formatDotEnvValue(s string) string {
	if s == "" || isSafeDotEnvValue(s) {
		return s
	}
	// Prefer single quotes whenever the value contains no single quote: every
	// character (including newlines, $, `, \, and ") stays literal in POSIX
	// shells (set -a && source) as well as modern dotenv parsers.
	if !strings.ContainsRune(s, '\'') {
		return "'" + s + "'"
	}
	// Fall back to double quotes with shell-safe escaping and literal newlines
	// so sourcing in bash/zsh preserves newlines and prevents expansion.
	var b strings.Builder
	b.WriteByte('"')
	for _, r := range s {
		switch r {
		case '\\':
			b.WriteString(`\\`)
		case '"':
			b.WriteString(`\"`)
		case '$':
			b.WriteString(`\$`)
		case '`':
			b.WriteString("\\`")
		default:
			b.WriteRune(r)
		}
	}
	b.WriteByte('"')
	return b.String()
}

// writeDotEnv writes the formatted .env file with 0600 permissions because it
// commonly contains secrets.
func writeDotEnv(path string, res *envResult) error {
	return os.WriteFile(path, []byte(formatDotEnv(res)), 0o600)
}
