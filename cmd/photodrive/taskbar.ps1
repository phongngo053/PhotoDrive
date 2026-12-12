# The desktop windows are hosted by Windows PowerShell. Give the shell the
# actual application identity and pin target before the first window is shown.
$ErrorActionPreference = 'Stop'
try {
    Add-Type -TypeDefinition @'
using System;
using System.Runtime.InteropServices;

public static class PhotoDriveShell {
    const string AppId = "PhongNgo.PhotoDrive.Desktop";

    [StructLayout(LayoutKind.Sequential, Pack=4)]
    struct PropertyKey {
        public Guid Format;
        public uint Id;
    }

    [StructLayout(LayoutKind.Explicit, Size=24)]
    struct PropVariant {
        [FieldOffset(0)] public ushort Type;
        [FieldOffset(8)] public IntPtr Data;
    }

    [ComImport, Guid("886D8EEB-8CF2-4446-8D02-CDBA1DBDCF99"), InterfaceType(ComInterfaceType.InterfaceIsIUnknown)]
    interface IPropertyStore {
        void GetCount(out uint count);
        void GetAt(uint index, out PropertyKey key);
        void GetValue(ref PropertyKey key, out PropVariant value);
        void SetValue(ref PropertyKey key, ref PropVariant value);
        void Commit();
    }

    [DllImport("shell32.dll", PreserveSig=false, CharSet=CharSet.Unicode, ExactSpelling=true)]
    static extern void SetCurrentProcessExplicitAppUserModelID(string id);
    [DllImport("shell32.dll", PreserveSig=false)]
    static extern void SHGetPropertyStoreForWindow(IntPtr hwnd, ref Guid iid, out IPropertyStore store);

    public static void Initialize() { SetCurrentProcessExplicitAppUserModelID(AppId); }

    static void Set(IPropertyStore store, uint id, string text) {
        var key = new PropertyKey { Format = new Guid("9F4C2855-9F79-4B39-A8D0-E1D42DE1D5F3"), Id = id };
        var value = new PropVariant { Type = 31, Data = Marshal.StringToCoTaskMemUni(text) }; // VT_LPWSTR
        try { store.SetValue(ref key, ref value); }
        finally { Marshal.FreeCoTaskMem(value.Data); }
    }

    public static void Attach(IntPtr hwnd, string exe, string args) {
        IPropertyStore store;
        Guid iid = typeof(IPropertyStore).GUID;
        SHGetPropertyStoreForWindow(hwnd, ref iid, out store);
        try {
            Set(store, 2, "\"" + exe + "\"" + args); // RelaunchCommand
            Set(store, 3, exe + ",0");               // RelaunchIconResource
            Set(store, 4, "PhotoDrive");             // RelaunchDisplayNameResource
            Set(store, 5, AppId);                    // Set ID last
        } finally { Marshal.ReleaseComObject(store); }
    }
}
'@
    [PhotoDriveShell]::Initialize()
} catch {
    [Console]::Error.WriteLine($_.Exception.Message)
}

function Set-PhotoDriveTaskbar([IntPtr]$Handle) {
    try {
        [PhotoDriveShell]::Attach($Handle, $env:PD_EXE, $env:PD_RELAUNCH_ARGS)
    } catch {
        # Shell customisation is optional on restricted Windows installations.
        [Console]::Error.WriteLine($_.Exception.Message)
    }
}
