package upnp

import (
	"fmt"
	"strings"
)

const (
	ServiceCDS = "urn:schemas-upnp-org:service:ContentDirectory:1"
	ServiceCMS = "urn:schemas-upnp-org:service:ConnectionManager:1"
)

// DeviceXML ist die Gerätebeschreibung.
func DeviceXML(name, uuid, version string) string {
	return fmt.Sprintf(`<?xml version="1.0" encoding="utf-8"?>
<root xmlns="urn:schemas-upnp-org:device-1-0" xmlns:dlna="urn:schemas-dlna-org:device-1-0">
<specVersion><major>1</major><minor>0</minor></specVersion>
<device>
<deviceType>urn:schemas-upnp-org:device:MediaServer:1</deviceType>
<friendlyName>%s</friendlyName>
<manufacturer>jellyfin-dlna</manufacturer>
<manufacturerURL>https://github.com/tna76874/jellyfin-dlna</manufacturerURL>
<modelDescription>DLNA-Proxy für Jellyfin</modelDescription>
<modelName>jellyfin-dlna</modelName>
<modelNumber>%s</modelNumber>
<serialNumber>%s</serialNumber>
<UDN>uuid:%s</UDN>
<dlna:X_DLNADOC>DMS-1.50</dlna:X_DLNADOC>
<serviceList>
<service><serviceType>%s</serviceType><serviceId>urn:upnp-org:serviceId:ContentDirectory</serviceId><SCPDURL>/cds.xml</SCPDURL><controlURL>/control/cds</controlURL><eventSubURL>/event/cds</eventSubURL></service>
<service><serviceType>%s</serviceType><serviceId>urn:upnp-org:serviceId:ConnectionManager</serviceId><SCPDURL>/cms.xml</SCPDURL><controlURL>/control/cms</controlURL><eventSubURL>/event/cms</eventSubURL></service>
</serviceList>
</device>
</root>
`, Escape(name), Escape(version), Escape(uuid), Escape(uuid), ServiceCDS, ServiceCMS)
}

type variable struct {
	name, typ string
	evented   bool
	allowed   []string
}

type action struct {
	name string
	args []string // "in Name Variable" oder "out Name Variable"
}

func scpd(actions []action, vars []variable) string {
	var b strings.Builder
	b.WriteString("<?xml version=\"1.0\" encoding=\"utf-8\"?>\n<scpd xmlns=\"urn:schemas-upnp-org:service-1-0\">\n<specVersion><major>1</major><minor>0</minor></specVersion>\n<actionList>\n")
	for _, a := range actions {
		fmt.Fprintf(&b, "<action><name>%s</name><argumentList>", a.name)
		for _, arg := range a.args {
			f := strings.Fields(arg)
			fmt.Fprintf(&b, "<argument><name>%s</name><direction>%s</direction><relatedStateVariable>%s</relatedStateVariable></argument>", f[1], f[0], f[2])
		}
		b.WriteString("</argumentList></action>\n")
	}
	b.WriteString("</actionList>\n<serviceStateTable>\n")
	for _, v := range vars {
		ev := "no"
		if v.evented {
			ev = "yes"
		}
		fmt.Fprintf(&b, `<stateVariable sendEvents="%s"><name>%s</name><dataType>%s</dataType>`, ev, v.name, v.typ)
		if len(v.allowed) > 0 {
			b.WriteString("<allowedValueList>")
			for _, x := range v.allowed {
				fmt.Fprintf(&b, "<allowedValue>%s</allowedValue>", x)
			}
			b.WriteString("</allowedValueList>")
		}
		b.WriteString("</stateVariable>\n")
	}
	b.WriteString("</serviceStateTable>\n</scpd>\n")
	return b.String()
}

// ContentDirectoryXML beschreibt den Verzeichnisdienst.
var ContentDirectoryXML = scpd([]action{
	{"Browse", []string{
		"in ObjectID A_ARG_TYPE_ObjectID", "in BrowseFlag A_ARG_TYPE_BrowseFlag", "in Filter A_ARG_TYPE_Filter",
		"in StartingIndex A_ARG_TYPE_Index", "in RequestedCount A_ARG_TYPE_Count", "in SortCriteria A_ARG_TYPE_SortCriteria",
		"out Result A_ARG_TYPE_Result", "out NumberReturned A_ARG_TYPE_Count", "out TotalMatches A_ARG_TYPE_Count", "out UpdateID A_ARG_TYPE_UpdateID"}},
	{"GetSystemUpdateID", []string{"out Id SystemUpdateID"}},
	{"GetSearchCapabilities", []string{"out SearchCaps SearchCapabilities"}},
	{"GetSortCapabilities", []string{"out SortCaps SortCapabilities"}},
}, []variable{
	{"A_ARG_TYPE_ObjectID", "string", false, nil},
	{"A_ARG_TYPE_Result", "string", false, nil},
	{"A_ARG_TYPE_BrowseFlag", "string", false, []string{"BrowseMetadata", "BrowseDirectChildren"}},
	{"A_ARG_TYPE_Filter", "string", false, nil},
	{"A_ARG_TYPE_SortCriteria", "string", false, nil},
	{"A_ARG_TYPE_Index", "ui4", false, nil},
	{"A_ARG_TYPE_Count", "ui4", false, nil},
	{"A_ARG_TYPE_UpdateID", "ui4", false, nil},
	{"SearchCapabilities", "string", false, nil},
	{"SortCapabilities", "string", false, nil},
	{"SystemUpdateID", "ui4", true, nil},
})

// ConnectionManagerXML beschreibt den Verbindungsdienst.
var ConnectionManagerXML = scpd([]action{
	{"GetProtocolInfo", []string{"out Source SourceProtocolInfo", "out Sink SinkProtocolInfo"}},
	{"GetCurrentConnectionIDs", []string{"out ConnectionIDs CurrentConnectionIDs"}},
	{"GetCurrentConnectionInfo", []string{
		"in ConnectionID A_ARG_TYPE_ConnectionID", "out RcsID A_ARG_TYPE_RcsID", "out AVTransportID A_ARG_TYPE_AVTransportID",
		"out ProtocolInfo A_ARG_TYPE_ProtocolInfo", "out PeerConnectionManager A_ARG_TYPE_ConnectionManager",
		"out PeerConnectionID A_ARG_TYPE_ConnectionID", "out Direction A_ARG_TYPE_Direction", "out Status A_ARG_TYPE_ConnectionStatus"}},
}, []variable{
	{"SourceProtocolInfo", "string", true, nil},
	{"SinkProtocolInfo", "string", true, nil},
	{"CurrentConnectionIDs", "string", true, nil},
	{"A_ARG_TYPE_ConnectionStatus", "string", false, []string{"OK", "ContentFormatMismatch", "InsufficientBandwidth", "UnreliableChannel", "Unknown"}},
	{"A_ARG_TYPE_ConnectionManager", "string", false, nil},
	{"A_ARG_TYPE_Direction", "string", false, []string{"Input", "Output"}},
	{"A_ARG_TYPE_ProtocolInfo", "string", false, nil},
	{"A_ARG_TYPE_ConnectionID", "i4", false, nil},
	{"A_ARG_TYPE_AVTransportID", "i4", false, nil},
	{"A_ARG_TYPE_RcsID", "i4", false, nil},
})

// SourceProtocolInfo listet alle Formate, die der Proxy ausliefern kann.
const SourceProtocolInfo = "http-get:*:video/x-matroska:*,http-get:*:video/mp4:*,http-get:*:video/mpeg:*," +
	"http-get:*:video/vnd.dlna.mpeg-tts:*,http-get:*:video/webm:*,http-get:*:video/quicktime:*," +
	"http-get:*:video/x-msvideo:*,http-get:*:video/x-ms-wmv:*,http-get:*:video/x-flv:*,http-get:*:image/jpeg:*"
