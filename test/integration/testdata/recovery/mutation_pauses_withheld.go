package cdp

func recoveryPausesDelivered() bool {
	return false
}

func recoveryPausesPrivate() bool {
	return true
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
