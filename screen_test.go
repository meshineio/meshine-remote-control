package remotecontrol_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/godbus/dbus/v5"
	"github.com/stretchr/testify/require"

	remotecontrol "github.com/xconnio/remotecontrol-app"
)

func TestLock(t *testing.T) {
	ls := &remotecontrol.Screen{}

	err := ls.Lock()
	require.EqualError(t, err, "screen lock provider not initialized")
}

func TestIsLocked(t *testing.T) {
	ls := &remotecontrol.Screen{}

	_, err := ls.IsLocked()
	require.EqualError(t, err, "screen lock provider not initialized")
}

func mockBacklightDir(t *testing.T) string {
	t.Helper()

	tmp := t.TempDir()

	dev := filepath.Join(tmp, "intel_backlight")
	err := os.Mkdir(dev, 0755)
	require.NoError(t, err)

	err = os.WriteFile(filepath.Join(dev, "max_brightness"), []byte("100"), 0600)
	require.NoError(t, err)

	err = os.WriteFile(filepath.Join(dev, "brightness"), []byte("20"), 0600)
	require.NoError(t, err)

	old := remotecontrol.BacklightBasePath
	t.Cleanup(func() { remotecontrol.BacklightBasePath = old })
	remotecontrol.BacklightBasePath = tmp

	return tmp
}

func TestNewBrightnessDeviceFound(t *testing.T) {
	mockBacklightDir(t)

	conn, err := dbus.ConnectSystemBus()
	require.NoError(t, err)
	sessionConn, err := dbus.ConnectSessionBus()
	require.NoError(t, err)
	b := remotecontrol.NewScreen(sessionConn, conn)

	brightness, err := b.GetBrightness()
	require.NoError(t, err)
	require.Equal(t, 20, brightness)
}

func TestNewBrightnessNoDevice(t *testing.T) {
	old := remotecontrol.BacklightBasePath
	defer func() { remotecontrol.BacklightBasePath = old }()

	remotecontrol.BacklightBasePath = t.TempDir()

	conn, err := dbus.ConnectSystemBus()
	require.NoError(t, err)
	sessionConn, err := dbus.ConnectSessionBus()
	require.NoError(t, err)
	b := remotecontrol.NewScreen(sessionConn, conn)

	_, err = b.SetBrightness(70)
	require.EqualError(t, err, "brightness device not available")

	_, err = b.GetBrightness()
	require.EqualError(t, err, "brightness device not available")
}

func TestNewBrightnessZeroMax(t *testing.T) {
	old := remotecontrol.BacklightBasePath
	defer func() { remotecontrol.BacklightBasePath = old }()

	remotecontrol.BacklightBasePath = t.TempDir()
	dev := filepath.Join(remotecontrol.BacklightBasePath, "broken_backlight")
	require.NoError(t, os.MkdirAll(dev, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(dev, "max_brightness"), []byte("0\n"), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(dev, "brightness"), []byte("0\n"), 0o600))

	conn, err := dbus.ConnectSystemBus()
	require.NoError(t, err)
	sessionConn, err := dbus.ConnectSessionBus()
	require.NoError(t, err)
	b := remotecontrol.NewScreen(sessionConn, conn)

	require.False(t, b.HasBrightness())
	_, err = b.GetBrightness()
	require.EqualError(t, err, "brightness device not available")
}

func TestGetBrightnessRounds(t *testing.T) {
	old := remotecontrol.BacklightBasePath
	defer func() { remotecontrol.BacklightBasePath = old }()

	remotecontrol.BacklightBasePath = t.TempDir()
	dev := filepath.Join(remotecontrol.BacklightBasePath, "intel_backlight")
	require.NoError(t, os.MkdirAll(dev, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(dev, "max_brightness"), []byte("937"), 0o600))
	// What setting 70% writes: 70*937/100 = 655.9, rounded to 656; truncated it was 655.
	require.NoError(t, os.WriteFile(filepath.Join(dev, "brightness"), []byte("655"), 0o600))

	conn, err := dbus.ConnectSystemBus()
	require.NoError(t, err)
	sessionConn, err := dbus.ConnectSessionBus()
	require.NoError(t, err)
	b := remotecontrol.NewScreen(sessionConn, conn)

	brightness, err := b.GetBrightness()
	require.NoError(t, err)
	require.Equal(t, 70, brightness)
}

func TestGetBrightness(t *testing.T) {
	mockBacklightDir(t)

	conn, err := dbus.ConnectSystemBus()
	require.NoError(t, err)
	sessionConn, err := dbus.ConnectSessionBus()
	require.NoError(t, err)
	b := remotecontrol.NewScreen(sessionConn, conn)
	value, err := b.GetBrightness()
	require.NoError(t, err)
	require.Equal(t, 20, value)
}

func TestGetBrightnessFileError(t *testing.T) {
	tmp := mockBacklightDir(t)

	// Remove brightness file to trigger error
	err := os.Remove(filepath.Join(tmp, "intel_backlight", "brightness"))
	require.NoError(t, err)

	remotecontrol.BacklightBasePath = tmp

	conn, err := dbus.ConnectSystemBus()
	require.NoError(t, err)
	sessionConn, err := dbus.ConnectSessionBus()
	require.NoError(t, err)
	b := remotecontrol.NewScreen(sessionConn, conn)

	_, err = b.GetBrightness()
	require.Error(t, err)
}
