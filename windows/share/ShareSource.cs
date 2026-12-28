// Optional manual smoke test. Not part of the MSIX or registration layout.
using System;
using System.Drawing;
using System.Runtime.InteropServices;
using System.Runtime.InteropServices.WindowsRuntime;
using System.Windows.Forms;
using Windows.ApplicationModel.DataTransfer;

namespace TailShare.Windows
{
    internal sealed class ShareSource : Form
    {
        private const string Url = "https://example.org/tailshare-p8";
        [ComImport, Guid("3A3DCD6C-3EAB-43DC-BCDE-45671CE800C8"), InterfaceType(ComInterfaceType.InterfaceIsIUnknown)]
        private interface IManagerInterop
        {
            IntPtr GetForWindow(IntPtr window, [In] ref Guid iid);
            void ShowShareUIForWindow(IntPtr window);
        }

        private readonly Label status;
        private DataTransferManager manager;
        private IManagerInterop bridge;

        private ShareSource()
        {
            Text = "TailShare P8 - Share source";
            StartPosition = FormStartPosition.CenterScreen;
            ClientSize = new Size(460, 162);
            Font = SystemFonts.MessageBoxFont;
            Controls.Add(new Label { Text = Url, Left = 25, Top = 20, Width = 410 });
            var share = new Button { Text = "Open Windows Share", Left = 25, Top = 58, Width = 220, Height = 36 };
            share.Click += delegate { Present(); };
            Controls.Add(share);
            status = new Label { Text = "Only the example URL above will be shared.", Left = 25, Top = 115, Width = 410 };
            Controls.Add(status);
        }

        private void Present()
        {
            try
            {
                if (manager == null)
                {
                    bridge = (IManagerInterop)WindowsRuntimeMarshal.GetActivationFactory(typeof(DataTransferManager));
                    var iid = new Guid("A5CAEE9B-8708-49D1-8D36-67D25A8DA00C");
                    var ptr = bridge.GetForWindow(Handle, ref iid);
                    try { manager = (DataTransferManager)Marshal.GetObjectForIUnknown(ptr); }
                    finally { Marshal.Release(ptr); }
                    manager.DataRequested += OnData;
                }
                bridge.ShowShareUIForWindow(Handle);
            }
            catch (Exception ex) { status.Text = "Windows Share failed: " + ex.HResult.ToString("X8"); }
        }

        private void OnData(DataTransferManager sender, DataRequestedEventArgs e)
        {
            e.Request.Data.Properties.Title = "TailShare P8";
            e.Request.Data.SetWebLink(new Uri(Url));
            status.Text = "Example link supplied to Windows Share.";
        }

        [STAThread]
        public static void Main(string[] args)
        {
            Application.EnableVisualStyles();
            using (var app = new ShareSource())
            {
                if (args.Length == 1 && args[0] == "--show") app.Shown += delegate { app.BeginInvoke(new Action(app.Present)); };
                Application.Run(app);
            }
        }
    }
}
