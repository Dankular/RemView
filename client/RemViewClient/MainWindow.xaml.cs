using System.Diagnostics;
using System.IO;
using System.Windows;
using System.Windows.Controls;
using System.Windows.Threading;

namespace RemViewClient;

public partial class MainWindow : Window
{
    readonly string nodePath = NodeFile.DefaultPath;
    NodeFile? node;
    HubClient? hub;
    readonly DispatcherTimer refresh = new() { Interval = TimeSpan.FromSeconds(5) };
    Process? session;
    string lastLine = "";
    volatile bool refreshing;
    int retries;
    List<string> lastArgs = new();
    HostEntry? lastHost;

    public MainWindow()
    {
        InitializeComponent();
        refresh.Tick += async (_, _) => await RefreshAsync();
        Loaded += (_, _) => Start();
        Closed += (_, _) => KillSession();
    }

    void Start()
    {
        node = NodeFile.Load(nodePath);
        if (node is { Complete: true })
        {
            hub = new HubClient(node);
            EnrollPanel.Visibility = Visibility.Collapsed;
            HostsPanel.Visibility = Visibility.Visible;
            Who.Text = $"{node.Id} · {node.Hub}";
            _ = RefreshAsync();
            refresh.Start();
        }
        else
        {
            hub?.Dispose(); hub = null; refresh.Stop();
            HostsPanel.Visibility = Visibility.Collapsed;
            EnrollPanel.Visibility = Visibility.Visible;
            Who.Text = "not enrolled";
        }
        if (Runtime.Missing() is { } m)
            Status.Text = $"Missing {Path.GetFileName(m)} next to the app. Run client\\build.ps1.";
    }

    async Task RefreshAsync()
    {
        if (hub == null || refreshing) return;
        refreshing = true;
        try
        {
            var hosts = await hub.ListAsync();
            var current = HostList.ItemsSource as List<HostEntry>;
            if (current == null || !current.SequenceEqual(hosts))
            {
                var keep = (HostList.SelectedItem as HostEntry)?.Id;
                HostList.ItemsSource = hosts;
                if (keep != null) HostList.SelectedItem = hosts.FirstOrDefault(h => h.Id == keep);
            }
            Refreshed.Text = $"updated {DateTime.Now:HH:mm:ss}";
            if (session == null && Status.Text.StartsWith("Hub")) Status.Text = "";
        }
        catch (Exception e)
        {
            Refreshed.Text = "";
            if (session == null) Status.Text = "Hub: " + (e is TaskCanceledException ? "no response" : e.Message);
        }
        finally { refreshing = false; }
    }

    void HostList_Selection(object sender, SelectionChangedEventArgs e)
    {
        if (HostList.SelectedItem is HostEntry h)
        {
            Picked.Text = h.Title;
            JoinBtn.IsEnabled = session == null;
        }
        else { Picked.Text = "Select a machine"; JoinBtn.IsEnabled = false; }
    }

    void HostList_DoubleClick(object sender, System.Windows.Input.MouseButtonEventArgs e)
    {
        if (HostList.SelectedItem != null && session == null) Join_Click(sender, e);
    }

    async void Enroll_Click(object sender, RoutedEventArgs e)
    {
        if (Runtime.Missing() is { } m) { EnrollMsg.Text = $"Missing {Path.GetFileName(m)}."; return; }
        EnrollBtn.IsEnabled = false; EnrollMsg.Text = "Enrolling…";
        var psi = Runtime.Start(new[] { "node", "enroll", "--hub", HubBox.Text.Trim(), "--pin", PinBox.Text.Trim().ToLowerInvariant(), "--code", CodeBox.Text.Trim() }, nodePath);
        try
        {
            using var p = Process.Start(psi)!;
            var err = p.StandardError.ReadToEndAsync();
            var outp = p.StandardOutput.ReadToEndAsync();
            await p.WaitForExitAsync();
            if (p.ExitCode == 0) { EnrollMsg.Text = ""; CodeBox.Clear(); Start(); }
            else EnrollMsg.Text = (await err).Trim().Split('\n').LastOrDefault() ?? "Enrollment failed.";
        }
        catch (Exception ex) { EnrollMsg.Text = ex.Message; }
        finally { EnrollBtn.IsEnabled = true; }
    }

    void Join_Click(object sender, RoutedEventArgs e)
    {
        if (HostList.SelectedItem is not HostEntry h || session != null) return;
        if (Runtime.Missing() is { } m) { Status.Text = $"Missing {Path.GetFileName(m)}."; return; }
        if (!uint.TryParse(WidthBox.Text, out var w) || !uint.TryParse(HeightBox.Text, out var ht) || w is 0 or > 8192 || ht is 0 or > 8192)
        { Status.Text = "Enter a screen size up to 8192."; return; }
        if (!h.Online && MessageBox.Show(this, $"{h.Title} looks offline. Try anyway?", "RemView", MessageBoxButton.YesNo) != MessageBoxResult.Yes) return;

        var transport = (string)TransportBox.Children.OfType<RadioButton>().First(r => r.IsChecked == true).Tag;
        var args = new List<string> { "node", "connect", "--peer-device", h.Id, "--transport", transport,
            "--width", w.ToString(), "--height", ht.ToString(), "--native-player", Runtime.Player };
        if (KmBox.IsChecked == true) args.Add("--km");

        retries = 0; lastArgs = args; lastHost = h;
        Launch(args, h);
    }

    void Launch(List<string> args, HostEntry h)
    {
        try
        {
            var p = new Process { StartInfo = Runtime.Start(args, nodePath), EnableRaisingEvents = true };
            p.OutputDataReceived += (_, a) => Note(a.Data);
            p.ErrorDataReceived += (_, a) => Note(a.Data);
            p.Exited += (_, _) => Dispatcher.BeginInvoke(() => Ended(p));
            p.Start();
            p.BeginOutputReadLine(); p.BeginErrorReadLine();
            session = p;
            JoinBtn.Visibility = Visibility.Collapsed; StopBtn.Visibility = Visibility.Visible;
            HostList.IsHitTestVisible = false;
            Status.Text = $"Connecting to {h.Title}…";
        }
        catch (Exception ex) { Status.Text = ex.Message; }
    }

    void Note(string? line)
    {
        if (string.IsNullOrWhiteSpace(line)) return;
        lastLine = line.Trim();
        Dispatcher.BeginInvoke(() =>
        {
            if (session == null) return;
            Status.Text = lastLine.StartsWith("paired with") ? "Connected. " + lastLine : lastLine;
        });
    }

    void Ended(Process p)
    {
        if (session != p) return;
        var code = p.ExitCode;
        session = null;
        // A host that has just restarted may not be waiting yet; the first attempt then fails and a retry succeeds.
        if (code != 0 && lastLine.Contains("pairing did not complete") && retries < 2 && lastHost != null)
        {
            retries++;
            Status.Text = $"{lastHost.Title} is not ready, retrying ({retries}/2)…";
            var args = lastArgs; var host = lastHost;
            _ = Task.Delay(3000).ContinueWith(_ => Dispatcher.BeginInvoke(() => { if (session == null && StopBtn.Visibility == Visibility.Visible) Launch(args, host); }));
            return;
        }
        StopBtn.Visibility = Visibility.Collapsed; JoinBtn.Visibility = Visibility.Visible;
        HostList.IsHitTestVisible = true; JoinBtn.IsEnabled = HostList.SelectedItem != null;
        Status.Text = code == 0 ? "Session ended." : $"Session ended: {lastLine}";
        _ = RefreshAsync();
    }

    void Stop_Click(object sender, RoutedEventArgs e) => KillSession();

    void KillSession()
    {
        try { if (session is { HasExited: false }) session.Kill(true); } catch { }
    }
}
