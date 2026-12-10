package cdp

func recoveryPausesDelivered() bool {
	return true
}

func recoveryPausesPrivate() bool {
	return true
}

func recoveryNetworkSettingsAdmitted() bool {
	return false
}

func frameSettingsGuarded() bool {
	return true
}

func fulfilledRequestsFailed() bool {
	return true
}
