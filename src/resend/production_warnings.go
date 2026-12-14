package resend

func (c TransferConfiguration) WarnProductionConfiguration(phase string) {
	warn := func(setting string, value interface{}, risk string) {
		Logger.ProductionWarning(phase, setting, value, risk)
	}
	if c.logLevel == "DEBUG" || c.logLevel == "TRACE" {
		warn("logLevel", c.logLevel, "Verbose logging increases volume and may expose event data.")
	}
	if c.logStatistics == 0 {
		warn("logStatistics", 0, "Periodic delivery counters are disabled.")
	}
	if c.caFile == "" {
		warn("caFile", "", "Kafka input uses an unencrypted connection.")
	}
	if !c.udpAuth.Enabled {
		warn("udpAuthEnabled", false, "UDP resend sends unauthenticated, unencrypted event payloads.")
	} else if c.udpAuth.Mode == "encryption-only" {
		warn("udpAuthMode", c.udpAuth.Mode, "UDP senders are not authenticated; anyone with the recipient public key can inject events, and replay is not prevented.")
	}
}
