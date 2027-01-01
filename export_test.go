package remotecontrol

var (
	GvdbLookup = gvdbLookup
	Refused    = refused
)

func AudioForTest(client pulseClient) *Audio { return &Audio{client: client} }
