// A short-lived, packaged Windows Share receiver. No background task, network,
// pin store, shell command string or automatic send lives in this adapter.
using System;
using System.Collections.Generic;
using System.Diagnostics;
using System.IO;
using System.Runtime.Serialization.Json;
using System.Text;
using System.Threading;
using System.Threading.Tasks;
using Windows.ApplicationModel;
using Windows.ApplicationModel.Activation;
using Windows.ApplicationModel.DataTransfer;
using Windows.ApplicationModel.DataTransfer.ShareTarget;

namespace TailShare.Windows
{
    internal sealed class Draft
    {
        internal readonly string Arguments;
        internal readonly byte[] Body;
        private Draft(string arguments, byte[] body)
        {
            Arguments = arguments;
            Body = body;
        }

        internal static Draft Files(IEnumerable<string> paths)
        {
            var selected = new List<string>();
            var utf8 = new UTF8Encoding(false, true);
            int total = 0;
            foreach (string path in paths)
            {
                if (selected.Count >= 32 || String.IsNullOrEmpty(path) || path.Length < 4 || path.Length > 32767 ||
                    path[1] != ':' || path[2] != '\\' ||
                    !((path[0] >= 'a' && path[0] <= 'z') || (path[0] >= 'A' && path[0] <= 'Z')) ||
                    path.IndexOf(':', 2) != -1 || path.IndexOfAny(Path.GetInvalidPathChars()) >= 0 ||
                    path.IndexOfAny(new char[] { '/', '*', '?' }) >= 0)
                    throw new InvalidDataException();
                foreach (string part in path.Substring(3).Split('\\'))
                    if (part.Length == 0 || part.EndsWith(".") || part.EndsWith(" "))
                        throw new InvalidDataException();
                total += utf8.GetByteCount(path);
                if (total > 96 * 1024) throw new InvalidDataException();
                selected.Add(path);
            }
            if (selected.Count == 0) throw new InvalidDataException();
            using (var buffer = new MemoryStream())
            {
                new DataContractJsonSerializer(typeof(string[])).WriteObject(buffer, selected.ToArray());
                if (buffer.Length > 512 * 1024) throw new InvalidDataException();
                return new Draft("share-files --stdin", buffer.ToArray());
            }
        }

        internal static Draft Message(string value, bool link)
        {
            int limit = link ? 16384 : 65536;
            if (String.IsNullOrEmpty(value) || value.Length > limit ||
                value.IndexOf('\0') != -1 || value[0] == '\uFEFF')
                throw new InvalidDataException();
            if (link)
            {
                Uri uri;
                if (!Uri.TryCreate(value, UriKind.Absolute, out uri) ||
                    (uri.Scheme != "https" && uri.Scheme != "http") ||
                    uri.Host.Length == 0 || uri.UserInfo.Length != 0)
                    throw new InvalidDataException();
            }
            var utf8 = new UTF8Encoding(false, true);
            if (utf8.GetByteCount(value) > limit) throw new InvalidDataException();
            return new Draft(link ? "share-link --stdin" : "share-text --stdin", utf8.GetBytes(value));
        }

        internal static async Task<Draft> Extract(DataPackageView data, CancellationToken token)
        {
            // Multiple formats often represent the same selection. Do not
            // accidentally append an alternative representation as a caption.
            if (data.Contains(StandardDataFormats.StorageItems))
            {
                var files = await data.GetStorageItemsAsync().AsTask(token);
                if (files.Count > 32) throw new InvalidDataException();
                var paths = new List<string>();
                foreach (var file in files) paths.Add(file.Path);
                return Files(paths);
            }
            if (data.Contains(StandardDataFormats.WebLink))
                return Message((await data.GetWebLinkAsync().AsTask(token)).AbsoluteUri, true);
#pragma warning disable 618
            if (data.Contains(StandardDataFormats.Uri))
                return Message((await data.GetUriAsync().AsTask(token)).AbsoluteUri, true);
#pragma warning restore 618
            if (data.Contains(StandardDataFormats.Text))
                return Message(await data.GetTextAsync().AsTask(token), false);
            throw new InvalidDataException();
        }

        // Inspect from the drive root downwards. Never traverse an existing
        // directory junction or symlink on the way to the desktop executable.
        internal static void VerifyClient(string exe, Func<string, FileAttributes> attributes)
        {
            string root = Path.GetPathRoot(exe);
            if (root == null || root.Length != 3 || root[1] != ':' || root[2] != '\\' ||
                !String.Equals(Path.GetFullPath(exe), exe, StringComparison.OrdinalIgnoreCase) ||
                new DriveInfo(root).DriveType != DriveType.Fixed)
                throw new InvalidDataException();
            string current = root;
            var parts = exe.Substring(3).Split('\\');
            for (int i = 0; i <= parts.Length; ++i)
            {
                FileAttributes flags = attributes(current);
                bool directory = (flags & FileAttributes.Directory) != 0;
                if ((flags & FileAttributes.ReparsePoint) != 0 || directory != (i < parts.Length))
                    throw new InvalidDataException();
                if (i < parts.Length) current = Path.Combine(current, parts[i]);
            }
        }

        internal async Task Stage(string exe)
        {
            var start = new ProcessStartInfo {
                FileName = exe, Arguments = Arguments,
                WorkingDirectory = Path.GetDirectoryName(exe),
                UseShellExecute = false, CreateNoWindow = true,
                RedirectStandardInput = true, RedirectStandardOutput = true
            };
            VerifyClient(exe, File.GetAttributes);
            using (var child = Process.Start(start))
            {
                // A new main window can stay alive for hours. Its explicit
                // receipt is the end of our job, not child process exit.
                using (var input = child.StandardInput.BaseStream)
                    await input.WriteAsync(Body, 0, Body.Length);
                if (await child.StandardOutput.ReadLineAsync() != "staged")
                    throw new IOException();
            }
        }
    }

    internal static class ShareTarget
    {
        [MTAThread]
        public static int Main()
        {
            ShareOperation operation = null;
            Draft draft = null;
            try
            {
                var activation = AppInstance.GetActivatedEventArgs() as ShareTargetActivatedEventArgs;
                if (activation == null) return 1;
                operation = activation.ShareOperation;
                operation.ReportStarted();
                var exe = Path.Combine(Environment.GetFolderPath(Environment.SpecialFolder.LocalApplicationData),
                                       "Programs", "TailShare", "tailshare.exe");
                using (var deadline = new CancellationTokenSource(TimeSpan.FromSeconds(30)))
                    draft = Draft.Extract(operation.Data, deadline.Token).GetAwaiter().GetResult();
                operation.ReportDataRetrieved();
                if (!draft.Stage(exe).Wait(TimeSpan.FromSeconds(12)))
                    throw new TimeoutException();
                operation.ReportCompleted();
                return 0;
            }
            catch (Exception)
            {
                // The failed app, file name, URL or shared text must not be
                // included in error messages returned to the source app.
                if (operation != null)
                {
                    try { operation.ReportError("TailShare could not open this selection. Check the installed desktop client and try again."); }
                    catch (Exception) { /* source exited */ }
                }
                return 1;
            }
            finally
            {
                if (draft != null) Array.Clear(draft.Body, 0, draft.Body.Length);
            }
        }
    }
}
