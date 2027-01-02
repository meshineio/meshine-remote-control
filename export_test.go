package remotecontrol

var (
	GvdbLookup = gvdbLookup
	Refused    = refused

	ArtThumbnail = artThumbnail
	FetchArt     = fetchArt
)

func AudioForTest(client pulseClient) *Audio { return &Audio{client: client} }
