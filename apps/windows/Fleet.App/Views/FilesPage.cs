// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

using Fleet.App.Controls;

namespace Fleet.App.Views;

/// <summary>Files of one place, or of two side by side. What is copied across goes straight from one to the other.</summary>
public sealed partial class FilesPage : UserControl, IPlace, IDrawn
{
    private readonly MainWindow main = MainWindow.Current;
    private readonly Grid all = new() { ColumnDefinitions = { new ColumnDefinition(), new ColumnDefinition() } };
    private readonly CancellationTokenSource never = new();
    private (string Server, FilesPanel Panel)? left, right;

    private readonly Grid bar = new() { Height = 40, BorderThickness = new Thickness(0, 0, 0, 1), ColumnDefinitions = { new ColumnDefinition(), new ColumnDefinition { Width = GridLength.Auto } } };
    private readonly SelectorBar words = new() { Padding = new Thickness(0), Margin = new Thickness(4, 0, 0, -1), VerticalAlignment = VerticalAlignment.Bottom };
    private readonly StackPanel acts = new() { Orientation = Orientation.Horizontal, Spacing = 6, VerticalAlignment = VerticalAlignment.Center, Margin = new Thickness(0, 0, 12, 0) };
    private SyncsView? syncs;
    /// <summary>The folders that are kept the same are shown instead of the files.</summary>
    private bool isSame;
    private string offered = "";

    public FilesPage()
    {
        AutomationProperties.SetName(words, "Files");
        Motion.Follow(words);
        foreach (var (id, title) in new[] { ("files", "Files"), ("same", "Kept the same") }) words.Items.Add(new SelectorBarItem { Text = title, Tag = id, Style = Paint.Style("WordItem"), IsSelected = id == "files", Margin = new Thickness(id == "files" ? 16 : 0, 0, 22, 0) });
        // The bar tells late about its first choice, which must not undo a newer one.
        var known = "files";
        words.SelectionChanged += (_, _) => { if (words.SelectedItem?.Tag is string id && id != known) { known = id; Same(id == "same"); } };
        Grid.SetColumn(acts, 1);
        bar.Children.Add(words);
        bar.Children.Add(acts);
        Grid.SetRow(room, 1);
        room.Children.Add(all);
        Content = new Grid { RowDefinitions = { new RowDefinition { Height = GridLength.Auto }, new RowDefinition() }, Children = { bar, room } };
    }

    private readonly Grid room = new();

    public FrameworkElement? Details => isSame ? syncs?.Details : null;
    public bool HasDetails => isSame && syncs?.HasDetails == true;
    public void LetGo() => syncs?.LetGo();

    /// <summary>Shows the folders that are kept the same, or the files again.</summary>
    internal void Same(bool now)
    {
        if (now == isSame || now && !main.Model.Has("syncs")) return;
        if (!words.IsLoaded)
        {
            // Until it is in the window the bar goes back to its first word.
            void Later(object sender, RoutedEventArgs args) { words.Loaded -= Later; DispatcherQueue.TryEnqueue(() => Same(now)); }
            words.Loaded += Later;
            return;
        }
        isSame = now;
        words.SelectedItem = words.Items[now ? 1 : 0];
        if (now)
        {
            if (syncs is null) room.Children.Add(syncs = new SyncsView());
            syncs.Visibility = Visibility.Visible;
            syncs.Come(null, isNew: false);
        }
        else if (syncs is not null) { syncs.Leave(); syncs.Visibility = Visibility.Collapsed; }
        all.Visibility = now ? Visibility.Collapsed : Visibility.Visible;
        Offer();
        main.Relate();
    }

    /// <summary>What both folders can be used for together, as far as this Fleet knows it.</summary>
    private void Offer()
    {
        var model = main.Model;
        bool canKeep = model.Has("syncs"), canCompare = model.Has("copies"), isPair = left is not null && right is not null;
        // This PC and one server.
        var isMixed = isPair && left!.Value.Server.Length == 0 != (right!.Value.Server.Length == 0);
        // Only those that wait for a yes ask for something.
        var held = model.Features.Syncs.Count(s => s.State == "held");
        var now = $"{canKeep} {canCompare} {isPair} {isMixed} {isSame} {held}";
        if (now == offered) return;
        offered = now;
        bar.Visibility = canKeep || canCompare ? Visibility.Visible : Visibility.Collapsed;
        words.Items[1].Visibility = canKeep ? Visibility.Visible : Visibility.Collapsed;
        words.Items[1].Text = held > 0 ? $"Kept the same  {held}" : "Kept the same";
        acts.Children.Clear();
        if (isSame) { acts.Children.Add(Pane.Act("Keep a folder the same", null, () => syncs!.Make())); return; }
        if (canCompare)
        {
            var compare = Pane.Act("Compare both folders", null, Compare);
            compare.IsEnabled = isPair;
            acts.Children.Add(compare);
        }
        if (canKeep && isMixed) acts.Children.Add(Pane.Act("Keep them the same", null, Keep));
    }

    private static FolderSpot Spot((string Server, FilesPanel Panel) side) => new(side.Server, side.Panel.Folder);

    internal void Compare()
    {
        if (left is not { } one || right is not { } other || Spot(one).Path.Length == 0 || Spot(other).Path.Length == 0) return;
        if (Spot(one) == Spot(other)) { main.Model.Notice = new("Both sides show the same folder"); return; }
        _ = main.Present(new CompareDialog(Spot(one), Spot(other)));
    }

    internal void Keep()
    {
        if (left is not { } one || right is not { } other) return;
        var (here, there) = one.Server.Length == 0 ? (Spot(one), Spot(other)) : (Spot(other), Spot(one));
        _ = main.Present(new SyncDialog(here.Path, there.Server, there.Path, isFromHere: one.Server.Length == 0));
    }

    public void Come(object? what, bool isNew)
    {
        main.Model.PropertyChanged += Changed;
        main.Model.Features.PropertyChanged += Changed;
        // Whoever wants to see a server's files does not want the folders that are kept the same.
        if (what is string { Length: > 0 }) Same(false); else if (isSame) syncs?.Come(null, isNew: false);
        if (what is string { Length: > 0 } wanted && left?.Server != wanted) Put(wanted, isLeft: true);
        else if (left is null && main.Model.Servers.FirstOrDefault(s => s.Health != Health.Offline) is { } first) Put(first.Name, isLeft: true);
        else Show();
    }

    public void Leave()
    {
        main.Model.PropertyChanged -= Changed;
        main.Model.Features.PropertyChanged -= Changed;
        if (isSame) syncs?.Leave();
    }

    public void Redraw() => Show();
    private void Changed(object? sender, System.ComponentModel.PropertyChangedEventArgs args) { if (args.PropertyName is nameof(AppModel.Hello) or "syncs") Offer(); }

    private IEnumerable<Server> Reachable => main.Model.Servers.Where(s => s.Health != Health.Offline);
    private static string Called(string server) => server.Length > 0 ? server : "This PC";

    /// <summary>For the test.</summary>
    internal (FilesPanel? Left, FilesPanel? Right) Panels => (left?.Panel, right?.Panel);

    /// <summary>Opens a place on one of the sides.</summary>
    internal void Put(string server, bool isLeft)
    {
        var now = (server, new FilesPanel(server, never.Token, null));
        if (isLeft) left = now; else right = now;
        Show();
    }

    private void Show()
    {
        bar.BorderBrush = Paint.Brush("Line");
        Offer();
        foreach (var old in all.Children.OfType<Grid>()) old.Children.Clear();
        all.Children.Clear();
        if (left is not { } one) { all.Children.Add(Bars.Beginning("No server to look at", "The files of your servers are here once one of them answers")); return; }
        one.Panel.Beside = right?.Panel;
        if (right is { } other) other.Panel.Beside = one.Panel;
        all.Children.Add(Side(one, isLeft: true));
        var second = right is { } two ? Side(two, isLeft: false) : Choose();
        Grid.SetColumn(second, 1);
        all.Children.Add(second);
    }

    private static Grid Half(FrameworkElement top, FrameworkElement below, bool isLeft)
    {
        Grid.SetRow(below, 1);
        return new Grid { BorderBrush = Paint.Brush("Line"), BorderThickness = new Thickness(isLeft ? 0 : 1, 0, 0, 0), RowDefinitions = { new RowDefinition { Height = new GridLength(44) }, new RowDefinition() }, Children = { top, below } };
    }

    /// <summary>One side: which place it is, which one can change, and its files.</summary>
    private Grid Side((string Server, FilesPanel Panel) side, bool isLeft)
    {
        var group = main.Model.Server(side.Server)?.Group ?? "";
        var words = new TextBlock { Style = Paint.Style("RowName"), VerticalAlignment = VerticalAlignment.Center };
        words.Inlines.Add(new Microsoft.UI.Xaml.Documents.Run { Text = Called(side.Server) });
        words.Inlines.Add(new Microsoft.UI.Xaml.Documents.Run { Text = group.Length > 0 ? $"  {group}" : "", Foreground = Paint.Brush("InkText3"), FontWeight = Microsoft.UI.Text.FontWeights.Normal });
        MenuFlyout Others()
        {
            var menu = new MenuFlyout();
            void Add(string server)
            {
                var item = new MenuFlyoutItem { Text = Called(server), Icon = new FontIcon { Glyph = server.Length > 0 ? "\uE977" : "\uE7F8" } };
                item.Click += (_, _) => Put(server, isLeft);
                menu.Items.Add(item);
            }
            Add("");
            menu.Items.Add(new MenuFlyoutSeparator());
            foreach (var server in Reachable) Add(server.Name);
            return menu;
        }
        var where = Bars.Opens(new Button
        {
            Style = Paint.Style("QuietButton"), Padding = new Thickness(8, 4, 8, 5), Margin = new Thickness(12, 0, 0, 0),
            Content = new StackPanel { Orientation = Orientation.Horizontal, Spacing = 8, Children = { words, new FontIcon { Glyph = "\uE70D", FontSize = 9, Foreground = Paint.Brush("InkText3") } } },
        }, Others);
        AutomationProperties.SetName(where, $"{Called(side.Server)}, choose another place");
        var top = new Grid { ColumnDefinitions = { new ColumnDefinition(), new ColumnDefinition { Width = GridLength.Auto } }, Children = { where } };
        if (isLeft) return Half(top, side.Panel, isLeft);
        var close = new Button { Style = Paint.Style("QuietButton"), Padding = default, Width = 28, Height = 28, Margin = new Thickness(0, 0, 12, 0), HorizontalContentAlignment = HorizontalAlignment.Center, Content = new FontIcon { Glyph = "\uE711", FontSize = 11 } };
        AutomationProperties.SetName(close, "Close this side");
        ToolTipService.SetToolTip(close, "Close this side");
        close.Click += (_, _) => { right = null; Show(); };
        Grid.SetColumn(close, 1);
        top.Children.Add(close);
        return Half(top, side.Panel, isLeft);
    }

    /// <summary>The other half, until something is opened there.</summary>
    private Grid Choose()
    {
        var list = new Sheet { Called = "Places", Columns = new(new("place", "Place", 140, 0.6, sorts: false), new("about", "Group", 120, 1, sorts: false)) };
        list.Clicked = id => Put(id == "." ? "" : id, isLeft: false);
        list.Show([new(".", "", "This PC, your own files", () => [Cell.Text("This PC", "InkText", strong: true), Cell.Text("Your own files")]), .. Reachable.Where(s => s.Name != left?.Server).Select(s => new SheetRow(s.Name, s.Group, $"{s.Name}, {s.Group}", () => [Cell.Text(s.Name, "InkText", strong: true), Cell.Text(s.Group)]))]);
        return Half(new SectionTitle { Title = "Open beside it", More = "to copy between two places", Margin = new Thickness(20, 0, 12, 0), VerticalAlignment = VerticalAlignment.Center }, list, isLeft: false);
    }
}
