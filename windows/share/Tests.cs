using System;
using System.IO;
using System.Linq;
using System.Runtime.Serialization.Json;
using System.Text;
using System.Threading;
using Windows.ApplicationModel.DataTransfer;
using Windows.Storage;
using FileAttributes = System.IO.FileAttributes;

namespace TailShare.Windows
{
    internal static class Tests
    {
        static void Check(bool success)
        {
            if (!success) throw new Exception("Test failed");
        }

        static void Invalid(Action action)
        {
            try { action(); }
            catch (InvalidDataException) { return; }
            throw new Exception("Invalid draft accepted");
        }

        [MTAThread]
        public static int Main(string[] args)
        {
            // The test executable doubles as a stand-in for the Go frontend.
            // No installed application, real data or registered package is used.
            if (args.Length != 0)
            {
                var body = new StreamReader(Console.OpenStandardInput(), new UTF8Encoding(false, true), false).ReadToEnd();
                if (args[0] == "share-text")
                    Check(args.Length == 2 && args[1] == "--stdin" && body == "Привет 🌱\n123");
                else if (args[0] == "share-link")
                    Check(args.Length == 2 && args[1] == "--stdin" && body == "https://example.org/a?x=3&y=4");
                else
                {
                    Check(args.Length == 2 && args[0] == "share-files" && args[1] == "--stdin");
                    Check(body.StartsWith("[") && body.EndsWith("]"));
                    using (var buffer = new MemoryStream(Encoding.UTF8.GetBytes(body)))
                    {
                        var paths = (string[])new DataContractJsonSerializer(typeof(string[])).ReadObject(buffer);
                        Check(paths.Length == 2 && paths[0] == @"C:\Test files\a&b.txt" && paths[1] == @"C:\тест\100%.txt");
                    }
                }
                Console.WriteLine("staged");
                return 0;
            }

            var self = typeof(Tests).Assembly.Location;
            foreach (var value in new[] { @"\\host\path", @"C:\a:b", @"C:\", @"C:\..\x", @"C:\x\", "C:\\bad\"name", "C:\\bad\nname", "--help" })
                Invalid(() => Draft.Files(new[] { value }));
            Invalid(() => Draft.Files(new string[0]));
            Invalid(() => Draft.Files(System.Linq.Enumerable.Repeat(@"C:\abc", 33)));
            var many = Enumerable.Repeat(@"C:\" + new string('Ф', 1534) + "x", 32).ToArray();
            Check(Draft.Files(many).Arguments == "share-files --stdin");
            many[31] += "x";
            Invalid(() => Draft.Files(many));
            for (int i = 0; i < 4; ++i)
            {
                var fake = Path.Combine(Path.GetPathRoot(self), "A", "B", "test.exe");
                int step = 0;
                Invalid(() => Draft.VerifyClient(fake, p => step++ == i ? FileAttributes.ReparsePoint :
                        (p == fake ? FileAttributes.Normal : FileAttributes.Directory)));
                Check(step == i + 1);
            }
            Invalid(() => Draft.Message("file:///C:/test", true));
            Invalid(() => Draft.Message("https://a:b@example.org", true));
            Invalid(() => Draft.Message("\ufefftest", false));
            Invalid(() => Draft.Message("abc\0", false));
            Invalid(() => Draft.Message(new string('Ф', 32769), false));
            Check(Draft.Message(new string('Ф', 32768), false).Body.Length == 65536);

            Draft.Files(new[] { @"C:\Test files\a&b.txt", @"C:\тест\100%.txt" }).Stage(self).GetAwaiter().GetResult();
            var text = new DataPackage();
            text.SetText("Привет 🌱\n123");
            var message = Draft.Extract(text.GetView(), CancellationToken.None).GetAwaiter().GetResult();
            Check(message.Arguments == "share-text --stdin");
            message.Stage(self).GetAwaiter().GetResult();
            var url = new DataPackage();
            url.SetText("alternative");
            url.SetWebLink(new Uri("https://example.org/a?x=3&y=4"));
            var link = Draft.Extract(url.GetView(), CancellationToken.None).GetAwaiter().GetResult();
            Check(link.Arguments == "share-link --stdin");
            link.Stage(self).GetAwaiter().GetResult();

            var storage = new DataPackage();
            var file = StorageFile.GetFileFromPathAsync(self).AsTask().GetAwaiter().GetResult();
            var folder = StorageFolder.GetFolderFromPathAsync(Path.GetDirectoryName(self)).AsTask().GetAwaiter().GetResult();
            storage.SetStorageItems(new IStorageItem[] { file, folder }, true);
            storage.SetText("ignored");
            var files = Draft.Extract(storage.GetView(), CancellationToken.None).GetAwaiter().GetResult();
            Check(files.Body.SequenceEqual(Draft.Files(new[] { self, Path.GetDirectoryName(self) }).Body));
            Console.WriteLine("PASS: WinRT DataPackage text, WebLink, files + folder, UTF-8, bounds, child process receipt");
            return 0;
        }
    }
}
