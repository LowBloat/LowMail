package appimage

import (
	"reflect"
	"testing"
)

func TestClean(t *testing.T) {
	const dir = "/tmp/.mount_LowMaiAbCd"
	got := Clean([]string{
		"HOME=/home/u",
		"APPIMAGE=/home/u/Apps/LowMail.AppImage",
		"APPDIR=" + dir,
		"ARGV0=LowMail.AppImage",
		"OWD=/home/u",
		"PATH=" + dir + "/usr/bin:/usr/local/bin:/usr/bin",
		"LD_LIBRARY_PATH=" + dir + "/usr/lib:" + dir + "/usr/lib/x86_64-linux-gnu:/opt/cuda/lib",
		"XDG_DATA_DIRS=" + dir + "/usr/share:/usr/local/share:/usr/share",
		"GSETTINGS_SCHEMA_DIR=" + dir + "/usr/share/glib-2.0/schemas",
		"GTK_PATH=" + dir + "/usr/lib/gtk-3.0",
		"GTK_DATA_PREFIX=" + dir,
		"WEBKIT_INJECTED_BUNDLE_PATH=" + dir + "/usr/lib/webkit2gtk-4.1/injected-bundle/",
		"GTK_THEME=",
		"GDK_BACKEND=x11",
		"GTK_IM_MODULE=ibus",
		// Not in the image, only named alike.
		"OTHER=" + dir + "x/y",
		"DISPLAY=:0",
		"WAYLAND_DISPLAY=wayland-0",
		"DBUS_SESSION_BUS_ADDRESS=unix:path=/run/user/1000/bus",
	})
	want := []string{
		"HOME=/home/u",
		"PATH=/usr/local/bin:/usr/bin",
		"LD_LIBRARY_PATH=/opt/cuda/lib",
		"XDG_DATA_DIRS=/usr/local/share:/usr/share",
		"GTK_IM_MODULE=ibus",
		"OTHER=" + dir + "x/y",
		"DISPLAY=:0",
		"WAYLAND_DISPLAY=wayland-0",
		"DBUS_SESSION_BUS_ADDRESS=unix:path=/run/user/1000/bus",
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got\n%q\nwant\n%q", got, want)
	}
}

// Without an AppImage nothing changes, even variables an AppImage would set.
func TestCleanOutsideAnAppImage(t *testing.T) {
	for _, extra := range [][]string{nil, {"APPDIR="}, {"APPDIR=/"}, {"APPDIR=relative"}} {
		env := append([]string{"PATH=/usr/bin", "GDK_BACKEND=wayland", "GTK_THEME=Adwaita", "EMPTY="}, extra...)
		if got := Clean(env); !reflect.DeepEqual(got, env) {
			t.Errorf("%q became %q", env, got)
		}
	}
}

func TestFile(t *testing.T) {
	const image, mount = "/home/u/Apps/LowMail.AppImage", "/tmp/.mount_LowMaiAbCd"
	for _, c := range []struct{ appimage, appdir, exe, want string }{
		{image, mount, mount + "/usr/bin/lowmail-desktop", image},
		// Unpacked instead of mounted: the runtime names no folder.
		{image, "", "/tmp/appimage_extracted_1/usr/bin/lowmail-desktop", image},
		// The variables of the program that started this one.
		{image, mount, "/usr/bin/lowmail-desktop", ""},
		{image, mount, mount + "2/usr/bin/lowmail-desktop", ""},
		{"", "", "/usr/bin/lowmail-desktop", ""},
	} {
		vars := map[string]string{"APPIMAGE": c.appimage, "APPDIR": c.appdir}
		if got := File(func(name string) string { return vars[name] }, c.exe); got != c.want {
			t.Errorf("%+v: got %q", c, got)
		}
	}
}
