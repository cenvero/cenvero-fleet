// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

using System.Text.Json;
using System.Text.Json.Serialization;
using Microsoft.UI.Xaml.Automation.Peers;
using Microsoft.Web.WebView2.Core;
using Windows.ApplicationModel.DataTransfer;

namespace Fleet.App.Views;

/// <summary>A message between the app and the page the terminal is in.</summary>
internal sealed class TerminalMessage
{
    public string Type { get; set; } = "";
    public string? Data { get; set; }
    public string? Text { get; set; }
    public int? Columns { get; set; }
    public int? Rows { get; set; }
    public bool? On { get; set; }
}

[JsonSourceGenerationOptions(PropertyNamingPolicy = JsonKnownNamingPolicy.CamelCase, DefaultIgnoreCondition = JsonIgnoreCondition.WhenWritingNull)]
[JsonSerializable(typeof(TerminalMessage))]
[JsonSerializable(typeof(string))]
internal sealed partial class TerminalJson : JsonSerializerContext;

/// <summary>
/// A shell on a server: what is typed goes out in order, what it prints comes
/// in. The page is a part of the app: it is shown with everything switched off
/// that a browser could do besides, and nothing else can be opened in it.
/// </summary>
public sealed partial class TerminalPanel : UserControl, Controls.IDrawn
{
    private const string Host = "terminal.fleet.example";
    private static Task<CoreWebView2Environment>? shared;

    private readonly MemoryStream typed = new();
    private readonly TaskCompletionSource<(int Columns, int Rows)> ready = new();
    private CancellationTokenSource? session;
    private FleetClient? client;
    private string server = "";
    private string? id;
    private bool sending, closed;

    public TerminalPanel()
    {
        InitializeComponent();
        Web.DefaultBackgroundColor = Controls.Paint.Color("Term");
    }

    public void Redraw()
    {
        Web.DefaultBackgroundColor = Controls.Paint.Color("Term");
        Send(new() { Type = "theme", Text = Controls.Paint.Theme == ElementTheme.Light ? "light" : "dark" });
    }

    /// <summary>Ends the shell and the browser it is shown in, with its processes. The answer comes when the server knows it, too.</summary>
    public Task Shut()
    {
        if (closed) return working;
        closed = true;
        session?.Cancel();
        Web.Close();
        return working;
    }

    private Task working = Task.CompletedTask;
    /// <summary>For the test: the shell on the server.</summary>
    internal string? Session => id;
    /// <summary>Somebody wants another shell on this server, in a window of its own.</summary>
    public event Action<string>? Floats;

    /// <summary>Whether typing goes to the terminal once it is there.</summary>
    public bool TakesFocus { get; set; }
    /// <summary>One can type in it right away.</summary>
    public bool Land()
    {
        if (!Web.Focus(FocusState.Programmatic)) return false;
        Send(new() { Type = "focus" });
        return true;
    }

    internal const string Ruled = "Fleet opens no shell while there are rules for commands, because what is typed into it cannot be checked";

    /// <summary>Opens a shell; without a client it shows the demo.</summary>
    public async void Open(string name, FleetClient? daemon)
    {
        (server, client) = (name, daemon);
        AutomationProperties.SetName(Web, $"Terminal on {name}");
        try
        {
            await Prepare();
            if (closed) return;
            await (working = Work());
        }
        catch (Exception) when (closed) { /* the page was left */ }
        catch (FleetError refused) when (refused.Code == "blocked") { End(Ruled); }
        catch (Exception problem)
        {
            Log.Write("terminal", problem);
            End(problem is FileNotFoundException or System.Runtime.InteropServices.COMException ? "The terminal needs Microsoft Edge WebView2, which is missing or damaged on this PC." : problem.Message);
        }
    }

    private void OpenAgain(object sender, RoutedEventArgs args)
    {
        TakesFocus = true;
        Send(new() { Type = "reset" });
        Open(server, client);
    }

    /// <summary>What is on the screen, for the test.</summary>
    internal async Task<string> Screen() =>
        ready.Task.IsCompleted && await Web.CoreWebView2.ExecuteScriptAsync("screenText()") is { } json ? JsonSerializer.Deserialize(json, TerminalJson.Default.String) ?? "" : "";
    /// <summary>Why it is over, or null.</summary>
    internal string? EndedBecause => Ended.Visibility == Visibility.Visible ? Why.Text : null;
    /// <summary>The session is over, or began again.</summary>
    public event Action? Changed;
    internal async Task<(int Columns, int Rows)> Size() => await ready.Task;
    internal void Type(string text) => Take(System.Text.Encoding.UTF8.GetBytes(text));

    private async Task Prepare()
    {
        if (Web.CoreWebView2 is not null) return;
        // The browser has no business with the network: the page and all it needs are in the app's folder.
        shared ??= CoreWebView2Environment.CreateWithOptionsAsync(null, Path.Combine(Preferences.Folder, "terminal"), new CoreWebView2EnvironmentOptions
        {
            AdditionalBrowserArguments = "--disable-background-networking --disable-component-update --disable-domain-reliability --disable-sync --no-pings",
        }).AsTask();
        await Web.EnsureCoreWebView2Async(await shared);
        var core = Web.CoreWebView2!;
        var settings = core.Settings;
        settings.AreDevToolsEnabled = settings.AreHostObjectsAllowed = settings.AreDefaultContextMenusEnabled = settings.AreDefaultScriptDialogsEnabled = false;
        settings.AreBrowserAcceleratorKeysEnabled = settings.IsStatusBarEnabled = settings.IsZoomControlEnabled = settings.IsPinchZoomEnabled = false;
        settings.IsSwipeNavigationEnabled = settings.IsPasswordAutosaveEnabled = settings.IsGeneralAutofillEnabled = settings.IsBuiltInErrorPageEnabled = false;
        core.NavigationStarting += (_, args) => args.Cancel = !Ours(args.Uri);
        core.FrameNavigationStarting += (_, args) => args.Cancel = true;
        core.NewWindowRequested += (_, args) => args.Handled = true;
        core.DownloadStarting += (_, args) => args.Cancel = true;
        core.PermissionRequested += (_, args) => args.State = CoreWebView2PermissionState.Deny;
        core.AddWebResourceRequestedFilter("*", CoreWebView2WebResourceContext.All);
        core.WebResourceRequested += (_, args) => { if (!Ours(args.Request.Uri)) args.Response = core.Environment.CreateWebResourceResponse(null, 403, "Forbidden", ""); };
        core.ProcessFailed += (_, args) => { if (args.ProcessFailedKind == CoreWebView2ProcessFailedKind.BrowserProcessExited) { shared = null; End("The terminal stopped. Open the server again."); } };
        core.WebMessageReceived += (_, args) => { if (Ours(args.Source)) Receive(args.WebMessageAsJson); };
        core.SetVirtualHostNameToFolderMapping(Host, Path.Combine(AppContext.BaseDirectory, "Assets", "terminal"), CoreWebView2HostResourceAccessKind.Deny);
        core.Navigate($"https://{Host}/index.html");
        await ready.Task.WaitAsync(TimeSpan.FromSeconds(60));
        Redraw();
        if (AutomationPeer.ListenerExists(AutomationEvents.AutomationFocusChanged)) Send(new() { Type = "reader", On = true });
    }

    private static bool Ours(string address) => Uri.TryCreate(address, UriKind.Absolute, out var uri) && uri is { Scheme: "https", Host: Host };

    private void Send(TerminalMessage message)
    {
        if (ready.Task.IsCompleted && !closed) Web.CoreWebView2?.PostWebMessageAsJson(JsonSerializer.Serialize(message, TerminalJson.Default.TerminalMessage));
    }

    private void Receive(string json)
    {
        if (Json.Try(json, TerminalJson.Default.TerminalMessage) is not { } message) return;
        switch (message.Type)
        {
            case "ready": ready.TrySetResult((message.Columns ?? 80, message.Rows ?? 24)); break;
            case "input": Take(Convert.FromBase64String(message.Data ?? "")); break;
            case "size": Resize(message.Columns ?? 80, message.Rows ?? 24); break;
            case "copy":
                var copied = new DataPackage();
                copied.SetText(message.Text ?? "");
                Clipboard.SetContent(copied);
                break;
            case "paste": Paste(); break;
            case "float": Floats?.Invoke(server); break;
            case "bell": Native.MessageBeep(0); break;
            case "link":
                if (Uri.TryCreate(message.Text, UriKind.Absolute, out var link) && link.Scheme is "http" or "https") Browse(link, isPlain: message.On == true);
                break;
        }
    }

    /// <summary>Opens a page in the browser. When its link says something else than where it leads, that is shown first.</summary>
    private async void Browse(Uri link, bool isPlain)
    {
        try
        {
            if (!isPlain)
            {
                var ask = new ContentDialog
                {
                    Title = "Open this page in your browser?", Content = new TextBlock { Text = FileNames.Shown(link.AbsoluteUri), TextWrapping = TextWrapping.Wrap, IsTextSelectionEnabled = true }, PrimaryButtonText = "Open", CloseButtonText = "Cancel",
                    DefaultButton = ContentDialogButton.Close, XamlRoot = XamlRoot, RequestedTheme = ActualTheme, Style = Controls.Paint.Style("DefaultContentDialogStyle"),
                };
                if (await ask.ShowAsync() != ContentDialogResult.Primary) return;
            }
            await Windows.System.Launcher.LaunchUriAsync(link);
        }
        catch (System.Runtime.InteropServices.COMException problem) { Log.Write("link", problem); } // another question is open here
    }

    private async void Paste()
    {
        try
        {
            var content = Clipboard.GetContent();
            if (content.Contains(StandardDataFormats.Text)) Send(new() { Type = "paste", Text = await content.GetTextAsync() });
        }
        catch (Exception problem) { Log.Write("clipboard", problem); }
    }

    private async Task Work()
    {
        session?.Cancel();
        session = new CancellationTokenSource();
        var stop = session.Token;
        Over.Visibility = Visibility.Collapsed;
        if (client is null)
        {
            Send(new() { Type = "output", Data = Convert.ToBase64String(System.Text.Encoding.UTF8.GetBytes(Demo.Terminal(server))) });
            if (TakesFocus) Land();
            return;
        }
        (Ended.Visibility, Over.Visibility) = (Visibility.Collapsed, Visibility.Visible);
        Changed?.Invoke();
        var (columns, rows) = size ?? await ready.Task;
        var terminal = await client.OpenTerminal(server, Math.Max(20, columns), Math.Max(5, rows));
        id = terminal.Id;
        Over.Visibility = Visibility.Collapsed;
        if (TakesFocus) { Web.Focus(FocusState.Programmatic); Send(new() { Type = "focus" }); }
        try
        {
            string after = "0";
            for (var failures = 0; !stop.IsCancellationRequested;)
            {
                try
                {
                    await foreach (var item in client.Stream("/api/term/stream", stop, ("id", terminal.Id), ("after", after)))
                    {
                        failures = 0;
                        if (item.Event == "exit") { End($"The session on {server} has ended."); return; }
                        if (item.Event != "data") continue;
                        after = item.Id ?? after;
                        Send(new() { Type = "output", Data = item.Data });
                    }
                }
                catch (FleetError lost) when (lost.Status == 0 && failures < 5) { failures++; } // the session is still there
                await Task.Delay(TimeSpan.FromSeconds(Math.Max(1, failures)), stop);
            }
        }
        catch (OperationCanceledException) { /* the page was left */ }
        finally
        {
            id = null;
            try { await client.CloseTerminal(terminal.Id); } catch (FleetError) { /* it is gone already */ }
        }
    }

    private void End(string why)
    {
        Why.Text = why;
        (Ended.Visibility, Over.Visibility) = (Visibility.Visible, Visibility.Collapsed);
        Changed?.Invoke();
    }

    /// <summary>One request at a time, or letters could overtake each other.</summary>
    private async void Take(byte[] bytes)
    {
        if (client is null) { Send(new() { Type = "output", Data = Convert.ToBase64String(bytes) }); return; }
        typed.Write(bytes);
        if (sending) return;
        sending = true;
        try
        {
            while (typed.Length > 0 && id is { } terminal)
            {
                var all = typed.ToArray();
                typed.SetLength(0);
                foreach (var part in all.Chunk(32 << 10)) await client.Type(terminal, part);
            }
        }
        catch (Exception problem) { End(problem.Message); }
        finally { sending = false; }
    }

    private (int Columns, int Rows)? size;

    /// <summary>While the window is dragged only the last size counts.</summary>
    private async void Resize(int columns, int rows)
    {
        size = (columns, rows);
        await Task.Delay(80);
        if (size != (columns, rows) || id is not { } terminal || client is null) return;
        try { await client.Resize(terminal, columns, rows); } catch (FleetError) { /* it has ended */ }
    }
}
