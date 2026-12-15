package configure

import (
	"encoding/json"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"
)

// Issue is a compatibility problem. Errors must be corrected before writing.
type Issue struct {
	Warning bool
	Message string
	Refs    []Ref
}

func (i Issue) String() string {
	if i.Warning {
		return "warning: " + i.Message
	}
	return "error: " + i.Message
}

func refActive(v Values, r Ref) bool {
	c := Find(r.Component)
	s := c.Setting(r.Key)
	return s != nil && s.IsActive(v[r.Component])
}

func (r Ref) String() string { return r.Component + "." + r.Key }

// Check validates active values and the compatibility of the components.
func Check(v Values) []Issue {
	var issues []Issue
	add := func(warning bool, msg string, refs ...Ref) {
		issues = append(issues, Issue{Warning: warning, Message: msg, Refs: refs})
	}

	for _, c := range catalog {
		vals := v[c.Name]
		for i := range c.Settings {
			s := &c.Settings[i]
			if !s.IsActive(vals) {
				continue
			}
			value := vals[s.Key]
			if value == "" && s.OmitEmpty {
				if strings.HasPrefix(s.Key, "udpAuth") {
					add(true, fmt.Sprintf("%s.%s is empty; authenticated UDP may require it", c.Name, s.Key), Ref{c.Name, s.Key})
				}
				continue
			}
			if err := s.Check(value); err != nil {
				add(false, fmt.Sprintf("%s.%v", c.Name, err), Ref{c.Name, s.Key})
			}
		}
	}

	for _, sh := range shared {
		var refs []Ref
		var parts []string
		var first *Setting
		var firstValue string
		differ := false
		for _, r := range sh.Refs {
			value := v[r.Component][r.Key]
			if !refActive(v, r) || (sh.ignoreEmpty && value == "") {
				continue
			}
			s := Find(r.Component).Setting(r.Key)
			if first == nil {
				first, firstValue = s, value
			} else if !first.equal(firstValue, value) {
				differ = true
			}
			refs = append(refs, r)
			parts = append(parts, fmt.Sprintf("%s=%q", r, value))
		}
		if differ {
			name := "shared setting " + sh.Name
			if sh.Name == "gapTopic" {
				name = "gap topic"
			}
			if sh.Name == "udpAuthCryptoProfile" {
				name = "UDP crypto profile"
			}
			add(false, fmt.Sprintf("%s must be the same everywhere: %s", name, strings.Join(parts, ", ")), refs...)
		}
	}

	up, down := v["upstream"], v["downstream"]
	if from, err := time.Parse(time.RFC3339, v["resend"]["from"]); err == nil {
		if to, err := time.Parse(time.RFC3339, v["resend"]["to"]); err == nil && to.Before(from) {
			add(false, "resend.to must not be earlier than resend.from", Ref{"resend", "to"})
		}
	}
	if refActive(v, Ref{"upstream", "topicPattern"}) && up["topicPattern"] != "" && (up["topic"] != "" || !strings.EqualFold(up["sourceIdEnabled"], "true")) {
		add(false, "upstream.topicPattern requires sourceIdEnabled=true and an empty topic setting",
			Ref{"upstream", "topicPattern"}, Ref{"upstream", "topic"}, Ref{"upstream", "sourceIdEnabled"})
	}
	for _, name := range []string{"upstream", "resend", "downstream", "create"} {
		values := v[name]
		if (name == "upstream" && values["source"] != "kafka") || (name == "downstream" && values["target"] != "kafka") {
			continue
		}
		if values["certFile"] == "" && values["keyFile"] == "" && values["caFile"] == "" {
			continue
		}
		var missing []Ref
		for _, key := range []string{"certFile", "keyFile", "caFile"} {
			if values[key] == "" {
				missing = append(missing, Ref{name, key})
			}
		}
		if len(missing) > 0 {
			add(false, name+" Kafka TLS requires certFile, keyFile and caFile together", missing...)
		}
	}
	if a, errA := strconv.Atoi(up["maxNrMessages"]); errA == nil {
		if b, errB := strconv.Atoi(down["maxNrMessages"]); errB == nil && b < a {
			add(false, fmt.Sprintf("downstream.maxNrMessages (%d) must be at least upstream.maxNrMessages (%d)", b, a),
				Ref{"downstream", "maxNrMessages"})
		}
	}

	udpProfilesMatch := true
	profileSeen := false
	profileHybrid := false
	for _, name := range []string{"upstream", "downstream", "resend"} {
		if !strings.EqualFold(v[name]["udpAuthEnabled"], "true") ||
			!refActive(v, Ref{name, "udpAuthCryptoProfile"}) {
			continue
		}
		hybrid := strings.EqualFold(v[name]["udpAuthCryptoProfile"], "hybrid-experimental")
		if profileSeen && hybrid != profileHybrid {
			udpProfilesMatch = false
			break
		}
		profileSeen, profileHybrid = true, hybrid
	}
	receiver := Ref{"downstream", "udpAuthMaxExchangeBytes"}
	if udpProfilesMatch && refActive(v, Ref{"downstream", "udpAuthEnabled"}) &&
		strings.EqualFold(down["udpAuthEnabled"], "true") {
		limit, err := strconv.Atoi(down[receiver.Key])
		for _, sender := range []string{"upstream", "resend"} {
			r := Ref{sender, "udpAuthMaxExchangeBytes"}
			if err != nil || !refActive(v, r) {
				continue
			}
			if n, err := strconv.Atoi(v[sender][r.Key]); err == nil && n > limit {
				add(false, fmt.Sprintf("%s (%d) exceeds downstream.udpAuthMaxExchangeBytes (%d): downstream would reject its key exchanges", r, n, limit), r)
			}
		}
	}

	issues = append(issues, checkDedupTopics(v)...)
	issues = append(issues, checkPQConsistency(v)...)
	return issues
}

func checkPQConsistency(v Values) []Issue {
	type profile struct {
		ref Ref
		pq  bool
	}
	var profiles []profile
	var issues []Issue
	add := func(ref Ref, value bool) { profiles = append(profiles, profile{ref, value}) }
	up, down := v["upstream"], v["downstream"]
	if strings.EqualFold(up["transport"], "tcp") {
		if strings.EqualFold(up["tcpTLSEnabled"], "true") {
			add(Ref{"upstream", "tcpTLSRequireHybridKeyExchange"}, strings.EqualFold(up["tcpTLSRequireHybridKeyExchange"], "true"))
		}
		if down["tcpTLSCertFile"] != "" {
			add(Ref{"downstream", "tcpTLSRequireHybridKeyExchange"}, strings.EqualFold(down["tcpTLSRequireHybridKeyExchange"], "true"))
		}
		if strings.EqualFold(up["tcpTLSEnabled"], "true") && down["tcpTLSCertFile"] != "" &&
			refActive(v, Ref{"upstream", "tcpTLSRequireMLDSAPeer"}) && refActive(v, Ref{"downstream", "tcpTLSRequireMLDSAPeer"}) &&
			!strings.EqualFold(up["tcpTLSRequireMLDSAPeer"], down["tcpTLSRequireMLDSAPeer"]) {
			issues = append(issues, Issue{Warning: true, Refs: []Ref{{"upstream", "tcpTLSRequireMLDSAPeer"}, {"downstream", "tcpTLSRequireMLDSAPeer"}},
				Message: "post-quantum authentication requirements differ between upstream and downstream TCP TLS; verify each peer's certificate"})
		}
	} else if strings.EqualFold(up["transport"], "udp") {
		for _, name := range []string{"upstream", "downstream", "resend"} {
			if strings.EqualFold(v[name]["udpAuthEnabled"], "true") && refActive(v, Ref{name, "udpAuthCryptoProfile"}) {
				add(Ref{name, "udpAuthCryptoProfile"}, strings.EqualFold(v[name]["udpAuthCryptoProfile"], "hybrid-experimental"))
			}
		}
	}
	for _, name := range []string{"upstream", "downstream", "resend", "create"} {
		if refActive(v, Ref{name, "kafkaTLSRequireHybridKeyExchange"}) && v[name]["caFile"] != "" {
			add(Ref{name, "kafkaTLSRequireHybridKeyExchange"}, strings.EqualFold(v[name]["kafkaTLSRequireHybridKeyExchange"], "true"))
		}
	}
	dedup := v["dedup"]
	if strings.EqualFold(dedup["AIRGAP_DEDUP_POST_QUANTUM_FRIENDLY"], "true") {
		for _, key := range []string{"AIRGAP_KAFKA_REQUIRE_HYBRID_KEY_EXCHANGE", "AIRGAP_JAVA_KAFKA_REQUIRE_MLDSA_PEER"} {
			if strings.EqualFold(dedup[key], "false") {
				issues = append(issues, Issue{Refs: []Ref{{"dedup", key}, {"dedup", "AIRGAP_DEDUP_POST_QUANTUM_FRIENDLY"}},
					Message: "post-quantum dedup settings conflict: " + key + "=false while AIRGAP_DEDUP_POST_QUANTUM_FRIENDLY=true; dedup refuses to start with this combination"})
			}
		}
	}
	if strings.EqualFold(dedup["KAFKA_SECURITY_PROTOCOL"], "SSL") || strings.EqualFold(dedup["KAFKA_SECURITY_PROTOCOL"], "SASL_SSL") {
		pq := strings.EqualFold(dedup["AIRGAP_DEDUP_POST_QUANTUM_FRIENDLY"], "true") ||
			strings.EqualFold(dedup["AIRGAP_KAFKA_REQUIRE_HYBRID_KEY_EXCHANGE"], "true")
		add(Ref{"dedup", "AIRGAP_DEDUP_POST_QUANTUM_FRIENDLY"}, pq)
	}
	if len(profiles) < 2 {
		return issues
	}
	var refs []Ref
	var parts []string
	different := false
	for _, p := range profiles {
		different = different || p.pq != profiles[0].pq
		refs = append(refs, p.ref)
		parts = append(parts, fmt.Sprintf("%s (PQ required/selected=%t)", p.ref, p.pq))
	}
	if !different {
		return issues
	}
	return append(issues, Issue{Warning: true, Refs: refs, Message: "post-quantum key-exchange profiles differ across configured connections: " +
		strings.Join(parts, ", ") + "; this may be intentional, but incompatible peers may not communicate"})
}

func translations(raw string) map[string]string {
	m := map[string]string{}
	if raw != "" {
		_ = json.Unmarshal([]byte(raw), &m)
	}
	return m
}

func checkDedupTopics(v Values) []Issue {
	up, down, dedup := v["upstream"], v["downstream"], v["dedup"]
	rawRef := Ref{"dedup", "RAW_TOPICS"}
	raw := strings.TrimSpace(dedup["RAW_TOPICS"])
	sourceMode := strings.EqualFold(dedup["SOURCE_ID_ENABLED"], "true")
	var issues []Issue

	wildcard := strings.HasSuffix(raw, "*")
	if wildcard && !sourceMode {
		issues = append(issues, Issue{Message: "dedup RAW_TOPICS wildcard " + raw + " requires SOURCE_ID_ENABLED=true", Refs: []Ref{rawRef, {"dedup", "SOURCE_ID_ENABLED"}}})
	}

	if strings.TrimSpace(up["topic"]) == "" {
		if up["topicPattern"] != "" {
			return append(issues, Issue{Warning: true, Message: "dedup RAW_TOPICS coverage cannot be verified for upstream topicPattern; check it subscribes to every matching topic",
				Refs: []Ref{{"upstream", "topicPattern"}, rawRef}})
		}
		return append(issues, Issue{Warning: true, Message: "upstream topic is empty; dedup RAW_TOPICS coverage cannot be verified",
			Refs: []Ref{{"upstream", "topic"}}})
	}

	upT, downT := translations(up["topicTranslations"]), translations(down["topicTranslations"])
	var expected []string
	for _, t := range strings.Split(up["topic"], ",") {
		t = strings.TrimSpace(t)
		if t == "" {
			continue
		}
		if w, ok := upT[t]; ok {
			t = w
		}
		if sourceMode {
			t = down["rawTopicPrefix"] + "-" + up["sourceId"] + "-" + t
		} else if d, ok := downT[t]; ok {
			t = d
		}
		expected = append(expected, t)
	}

	subscribed := map[string]bool{}
	for _, t := range strings.Split(raw, ",") {
		subscribed[strings.TrimSpace(t)] = true
	}
	var missing []string
	for _, t := range expected {
		covered := subscribed[t]
		if wildcard {
			covered = strings.HasPrefix(t, strings.TrimSuffix(raw, "*"))
		}
		if !covered {
			missing = append(missing, t)
		}
	}
	if len(missing) > 0 {
		sort.Strings(missing)
		issues = append(issues, Issue{Message: fmt.Sprintf("dedup RAW_TOPICS (%s) does not include downstream output topic(s) %s",
			raw, strings.Join(missing, ", ")), Refs: []Ref{rawRef}})
	}
	return issues
}
