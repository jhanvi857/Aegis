APP ?= http://127.0.0.1:18081
AEGIS_ACTION_SECRET ?= aegis-conformance-secret
CAPS ?= restart

.PHONY: conformance
conformance:
	python scripts/conformance.py --app "$(APP)" --secret "$(AEGIS_ACTION_SECRET)" --capabilities "$(CAPS)"
