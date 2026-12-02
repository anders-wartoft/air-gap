package sourceidentity

func Valid(id string) bool {
	return validComponent(id, 64)
}

func ValidTopic(topic string) bool {
	return validComponent(topic, 249)
}

func validComponent(id string, maxLength int) bool {
	if len(id) == 0 || len(id) > maxLength || id == "." || id == ".." {
		return false
	}
	for _, ch := range id {
		if !((ch >= 'a' && ch <= 'z') || (ch >= 'A' && ch <= 'Z') ||
			(ch >= '0' && ch <= '9') || ch == '-' || ch == '.') {
			return false
		}
	}
	return true
}
