package cdp

func recoveryPausesDelivered() bool {
	return true
}

func recoveryPausesPrivate() bool {
	return false
}

func recoveryNetworkSettingsAdmitted() bool {
	return true
}

func frameSettingsGuarded() bool {
	return true
}

func fulfilledRequestsFailed() bool {
	return true
}
