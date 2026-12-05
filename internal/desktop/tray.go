package desktop

// TrayActions are the menu commands. Callbacks run on their own goroutines, so
// they may block on the app command channel.
type TrayActions struct {
	OpenPanel   func()
	OpenDataDir func()
	OpenLogs    func()
	Settings    func()
	Restart     func()
	Exit        func()
}

// Tray is the desktop shell's notification-area icon.
type Tray interface {
	Start(TrayActions) error
	Stop() error
}
