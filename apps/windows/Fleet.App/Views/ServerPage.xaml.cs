// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

using System.ComponentModel;

namespace Fleet.App.Views;

/// <summary>The parts of a server's page, in the order of the bar.</summary>
public enum Part { Summary, Services, Files, Logs, Network, Health, Changes }

/// <summary>Which server to show, and what of it.</summary>
public sealed record ServerPlace(string Name, Part Part = Part.Summary, string? Folder = null);

/// <summary>
/// One server. Every server gets a page of its own, and everything on it is
/// made for that server: nothing of another one can stay behind.
/// </summary>
public sealed partial class ServerPage : UserControl, IPlace
{
    private readonly MainWindow main = MainWindow.Current;
    private readonly CancellationTokenSource left = new();
    private readonly Dictionary<Part, FrameworkElement> parts = [];
    private readonly StackPanel tools = new() { Orientation = Orientation.Horizontal, Spacing = 6 };
    private ServerPlace place = new("");
    private AboutServer about = null!;
    private string offered = "";
    private int going;

    public ServerPage()
    {
        InitializeComponent();
        Controls.Motion.Follow(Parts);
        ToolTipService.SetToolTip(Parts.Items[(int)Part.Services], Glossary.Services);
        ToolTipService.SetToolTip(Parts.Items[(int)Part.Network], Glossary.OpenPorts);
    }

    /// <summary>For the test and the pictures.</summary>
    internal string Server => place.Name;
    internal FilesPanel? Files => parts.GetValueOrDefault(Part.Files) as FilesPanel;
    internal void Choose(Part part) => Parts.SelectedItem = Parts.Items[(int)part];

    public FrameworkElement Details => about;
    public UIElement Tools => tools;
    public bool Land() => Parts.SelectedItem?.Focus(FocusState.Programmatic) == true;

    public void Come(object? what, bool isNew)
    {
        place = what as ServerPlace ?? place;
        about = new AboutServer(place.Name, OpenFolder);
        main.Model.PropertyChanged += Changed;
        main.Model.Jobs.PropertyChanged += JobsChanged;
        main.Model.Features.PropertyChanged += FeaturesChanged;
        main.Model.Facts.Read += Read;
        Show();
        Loaded += (_, _) => { if (place.Part == Part.Summary) ShowPart(); else Choose(place.Part); };
        main.Model.Facts.Look(place.Name);
    }

    public void Leave()
    {
        main.Model.PropertyChanged -= Changed;
        main.Model.Jobs.PropertyChanged -= JobsChanged;
        main.Model.Features.PropertyChanged -= FeaturesChanged;
        main.Model.Facts.Read -= Read;
        left.Cancel();
    }

    private void Changed(object? sender, PropertyChangedEventArgs args)
    {
        if (args.PropertyName is nameof(AppModel.Servers) or nameof(AppModel.Insights)) Show();
        if (args.PropertyName is nameof(AppModel.Past)) main.Model.Facts.Look(place.Name);
    }

    private void JobsChanged(object? sender, PropertyChangedEventArgs args)
    {
        // What was done to the server may have changed it.
        var now = main.Model.Jobs.Active.Count(r => r.On(place.Name) is { IsOver: false });
        if (now < going) main.Model.Facts.Look(place.Name, again: true);
        going = now;
        Show();
    }

    private void FeaturesChanged(object? sender, PropertyChangedEventArgs args) { if (args.PropertyName is "health" or "drift") Show(); }
    private void Read(string server) { if (server == place.Name) Show(); }

    private void Show()
    {
        var model = main.Model;
        var (server, facts) = (model.Server(place.Name), model.Facts.Of(place.Name));
        about.Show();
        ShowTools(server);
        Parts.Items[1].Text = facts?.Services?.Count is > 0 and var services ? $"Services  {services}" : "Services";
        Parts.Items[4].Text = facts?.Detail?.Record.OpenPorts.Distinct().Count() is > 0 and var ports ? $"Network  {ports}" : "Network";
        var (bad, changed) = (model.Features.HealthOf(place.Name)?.Checks?.Count(c => c.State == "problem") ?? 0, model.Features.WatchedOn(place.Name)?.Files?.Count(f => !f.IsAsItWas && f.State != "unknown") ?? 0);
        foreach (var (part, feature, title, count) in new[] { (Part.Health, "health", "Health", bad), (Part.Changes, "drift", "Changed files", changed) })
        {
            Parts.Items[(int)part].Visibility = model.Has(feature) ? Visibility.Visible : Visibility.Collapsed;
            Parts.Items[(int)part].Text = count > 0 ? $"{title}  {count}" : title;
        }
        (parts.GetValueOrDefault(Part.Summary) as SummaryPanel)?.Show(server, facts);
        (parts.GetValueOrDefault(Part.Network) as NetworkPanel)?.Show(facts?.Detail?.Record);
    }

    private void ShowTools(Server? server)
    {
        var name = place.Name;
        var lost = server?.Health == Health.Offline;
        var now = $"{server is null} {lost} {main.Model.HasTerminal(name)}";
        if (now == offered) return;
        offered = now;
        tools.Children.Clear();
        if (server is null) return;
        if (lost) tools.Children.Add(Pane.Act("Reconnect", "\uE72C", () => main.Model.Reconnect(name)));
        else
        {
            if (main.Model.HasTerminal(name)) tools.Children.Add(Pane.Act("Shell", "\uE756", () => main.OpenTerminal(name)));
            tools.Children.Add(Pane.Act("Files", "\uE8B7", () => Choose(Part.Files)));
        }
        var more = new Button { Style = Controls.Paint.Style("QuietButton"), Padding = default, Width = 28, Height = 28, HorizontalContentAlignment = HorizontalAlignment.Center, Content = new FontIcon { Glyph = "\uE712", FontSize = 14 } };
        AutomationProperties.SetName(more, $"More for {name}");
        more.Click += (_, _) => ServerMenu.For(main, [name], isOpen: true).ShowAt(more);
        tools.Children.Add(more);
    }

    private void ChoosePart(SelectorBar sender, SelectorBarSelectionChangedEventArgs args) => ShowPart();

    /// <summary>Shows a folder on the part for files.</summary>
    internal void OpenFolder(string folder)
    {
        place = place with { Folder = folder };
        Files?.Open(folder);
        Choose(Part.Files);
    }

    /// <summary>Shows the log of a service.</summary>
    private void OpenLog(string unit)
    {
        log = unit;
        (parts.GetValueOrDefault(Part.Logs) as LogsPanel)?.Choose(unit);
        Choose(Part.Logs);
    }

    private string? log;

    /// <summary>Parts are made when they are first looked at and stay until the page is left.</summary>
    private void ShowPart()
    {
        if (!IsLoaded || Parts.SelectedItem is not { } item) return;
        var part = (Part)Parts.Items.IndexOf(item);
        if (!parts.TryGetValue(part, out var view))
        {
            var name = place.Name;
            parts[part] = view = part switch
            {
                Part.Files => new FilesPanel(name, left.Token, place.Folder),
                Part.Services => new ServicesPanel(name, left.Token, OpenLog),
                Part.Logs => new LogsPanel(name, left.Token, log),
                // An older Fleet only knows what it has opened itself.
                Part.Network => main.Model.Has("ports") ? new PortsPanel(name, left.Token) : new NetworkPanel(name),
                Part.Health => new HealthPanel(name, left.Token),
                Part.Changes => new ChangesPanel(name, left.Token),
                _ => new SummaryPanel(name, OpenLog, () => Choose(Part.Services)),
            };
            Place.Children.Add(view);
            Show();
        }
        foreach (var other in parts.Values) other.Visibility = other == view ? Visibility.Visible : Visibility.Collapsed;
    }
}
