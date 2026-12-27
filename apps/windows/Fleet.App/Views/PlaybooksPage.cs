// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

using System.ComponentModel;
using Fleet.App.Controls;
using Microsoft.Windows.Storage.Pickers;

namespace Fleet.App.Views;

/// <summary>Work that is written down once and done on many servers: Fleet's own playbooks, which work at once, and those of Ansible.</summary>
public sealed partial class PlaybooksPage : UserControl, IPart, IDrawn
{
    private const string Asks = "Waits for your answer";
    private readonly MainWindow main = MainWindow.Current;
    private readonly Sheet sheet = new() { Called = "Playbooks" };
    private readonly StackPanel bar = new();
    private readonly ScrollViewer before = new() { Style = Paint.Style("PageScroller"), Visibility = Visibility.Collapsed };
    private readonly FreePane pane;
    private readonly ContentControl place = new() { HorizontalContentAlignment = HorizontalAlignment.Stretch, IsTabStop = false };
    private string shown = "";
    private bool making, showsFolders;

    public PlaybooksPage()
    {
        pane = new(ShowDetails);
        sheet.Picks += () => { if (sheet.Picked is not null) making = showsFolders = false; pane.Show(); };
        sheet.Opened += path => main.OpenBook(Shown, path);
        Grid.SetRow(sheet, 1);
        Grid.SetRow(before, 1);
        Content = new Grid { RowDefinitions = { new RowDefinition { Height = GridLength.Auto }, new RowDefinition() }, Children = { bar, sheet, before } };
        place.Content = pane;
    }

    public FrameworkElement Details => place;
    public bool HasDetails => making || showsFolders || sheet.Picked is not null;
    public bool IsMaking => making;
    public void LetGo() { (making, showsFolders, sheet.Picked) = (false, false, null); pane.Show(); }
    public bool Land() => sheet.Enter();

    private AppModel Model => main.Model;
    /// <summary>A fleet from before Fleet's own playbooks has only those of Ansible.</summary>
    private bool IsFleet => Model.Books.IsThere && main.Preferences.Playbooks != "ansible";
    private PlaybookModel Shown => IsFleet ? Model.Books : Model.Playbooks;

    public void Come(object? what, bool isNew)
    {
        Model.Playbooks.PropertyChanged += Changed;
        Model.Books.PropertyChanged += Changed;
        Model.PropertyChanged += Changed;
        making = showsFolders = false;
        if (isNew) sheet.Picked = null;
        Show();
        Shown.LookAgain();
        // Installed or changed outside of the app, or servers were added.
        if (Model.Client is not null && Model.Playbooks.IsThere) Model.Attempt(() => Model.Playbooks.Refresh(["ansible.status"]));
    }

    public void Leave()
    {
        Model.Playbooks.PropertyChanged -= Changed;
        Model.Books.PropertyChanged -= Changed;
        Model.PropertyChanged -= Changed;
    }

    public void Redraw() { shown = ""; Show(); }
    private void Changed(object? sender, PropertyChangedEventArgs args) { if (sender == Shown || args.PropertyName is nameof(AppModel.Hello)) Show(); }

    private void Show()
    {
        var status = Model.IsDemo || IsFleet ? null : Model.Playbooks.Status;
        List<Ansible.Playbook> books = [.. Shown.Library.Playbooks];
        var usable = Shown.IsThere && status is null or { Ready: true };
        ShowBar(usable);
        (sheet.Visibility, before.Visibility) = usable ? (Visibility.Visible, Visibility.Collapsed) : (Visibility.Collapsed, Visibility.Visible);
        if (!usable) { ShowBefore(status); pane.Show(); return; }
        sheet.Columns = Table;
        sheet.Empty = IsFleet ? Bars.Beginning("No playbooks yet", "Work that you do once here, on as many servers as you like") : Bars.Beginning("Where are your Ansible playbooks?", "Choose the folder they are in. They stay where they are, and as they are", Pane.Act("Choose a folder", null, AddFolder));
        sheet.Show([.. books.Select(Row)]);
        pane.Show();
    }

    private readonly Columns ofFleet = new(new("name", "Name", 170, 0.5, sorts: false), new("about", "What it does", 160, 1, leaves: 1, sorts: false), new("last", "Last run", 170, right: true, sorts: false));
    private readonly Columns ofAnsible = new(new("name", "Name", 200, 1, sorts: false), new("hosts", "Hosts", 140, 0.4, leaves: 1, sorts: false), new("last", "Last run", 170, right: true, sorts: false));
    private Columns Table => IsFleet ? ofFleet : ofAnsible;

    private void ShowBar(bool usable)
    {
        List<Ansible.Run> asking = IsFleet ? [.. Model.Books.Questions] : [];
        var now = $"{IsFleet} {Model.Books.IsThere} {usable} {string.Join(',', asking.Select(a => $"{a.Id}{a.Question?.Id}"))}";
        if (now == shown) return;
        shown = now;
        bar.Children.Clear();
        foreach (var run in asking)
            bar.Children.Add(Bars.Banner(run.Question!.Text, $"{run.Heading}, on {Wording.Where(run.Question.Servers, Model.Servers)}",
                Pane.Act("Open", null, () => main.OpenRun(run.Id), "BareButton"), Pane.Act("Stop here", null, () => Model.Books.Answer(run, false)), Pane.Act("Go on", null, () => Model.Books.Answer(run, true))));
        var line = new Grid { Height = 48, Padding = new Thickness(20, 0, 12, 0) };
        if (Model.Books.IsThere) line.Children.Add(Fields.Switch([new() { Id = "fleet", Title = "Fleet" }, new() { Id = "ansible", Title = "Ansible" }], IsFleet ? "fleet" : "ansible", ChooseSide, "Which playbooks"));
        if (usable)
        {
            var folders = Pane.Act("Folders", null, ShowFolders, "BareButton");
            ToolTipService.SetToolTip(folders, "Where your playbooks are");
            var acts = new StackPanel { Orientation = Orientation.Horizontal, Spacing = 6, HorizontalAlignment = HorizontalAlignment.Right, VerticalAlignment = VerticalAlignment.Center, Children = { folders } };
            acts.Children.Add(IsFleet ? Pane.Act("New playbook", null, Make) : Pane.Act("Add a folder", null, AddFolder));
            line.Children.Add(acts);
        }
        bar.Children.Add(line);
    }

    internal void ShowFolders()
    {
        (making, showsFolders, sheet.Picked) = (false, true, null);
        pane.Show();
        main.ShowSide();
    }

    private void ChooseSide(string side)
    {
        main.Preferences.Playbooks = side;
        if (!Script.Active) main.Preferences.Save();
        (making, showsFolders, sheet.Picked) = (false, false, null);
        Show();
    }

    private SheetRow Row(Ansible.Playbook book)
    {
        var (last, isBad, sign) = How(book);
        var hosts = string.Join(", ", book.Plays.Select(p => p.Hosts).Where(h => h.Length > 0).Distinct().Order(StringComparer.Ordinal));
        return new(book.Path, $"{IsFleet} {book.Heading} {book.About} {book.Steps} {hosts} {last}", $"{book.Heading}, {book.About} {last}", () =>
        {
            var (name, end) = (Cell.Named(new StatusSign { State = sign }, book.Heading), Cell.Text(last, isBad ? "InkRed" : last == Asks ? "InkAmber" : "InkText3", right: true));
            return IsFleet ? [name, Cell.Text(book.About), end] : [name, Cell.Text(hosts), end];
        });
    }

    /// <summary>How it went last, or what is with it now.</summary>
    private (string Words, bool IsBad, JobState Sign) How(Ansible.Playbook book)
    {
        if (!string.IsNullOrEmpty(book.Error)) return (book.Error, true, JobState.Failed);
        if (IsFleet && Model.Books.IsChanged(book.Path)) return ("Changes not saved", false, JobState.Refused);
        if (IsFleet && Model.Books.Questions.Any(q => q.Playbook == book.Path)) return (Asks, false, JobState.Approval);
        if (book.LastRun is not { } last) return ("Not run yet", false, JobState.Refused);
        var ago = Wording.Ago(last.CreatedAt, Model.Now);
        return last.State switch { "failed" or "error" => ($"Failed {ago}", true, JobState.Failed), "running" => ("Runs now", false, JobState.Running), "waiting" => ("Waits for approval", false, JobState.Approval), "canceled" => ($"Stopped {ago}", false, JobState.Refused), _ => ($"{(last.Check ? "Tried" : "Succeeded")} {ago}", false, JobState.Refused) };
    }

    // Beside the list: what is in the picked one, or what a new one begins as

    private void ShowDetails()
    {
        if (making) { pane.Say("new", $"new {Model.Books.Starters.Count}", NewBook); return; }
        var book = Shown.Library.Playbooks.FirstOrDefault(b => b.Path == sheet.Picked);
        var folders = Shown.Library.Folders;
        if (book is null && !showsFolders) { pane.Say("", "none", () => []); return; }
        pane.Say(book?.Path ?? "folders", $"{IsFleet} {book?.Path} {book?.Heading} {book?.About} {book?.Error} {string.Join('|', folders.Select(f => f.Path + f.Error))}", () =>
        [
            book is null ? null : About(book),
            book is null ? null : Pane.Part("File", Pane.Code(book.Path)),
            book is not null ? null : new Border { Margin = new Thickness(0, 0, 0, 14), Child = Pane.Title("Folders with playbooks") },
            book is not null ? null : Pane.Part(null, [.. folders.Select(Folder), folders.Count > 0 ? null : Pane.Words("None yet"), Pane.Acts(Pane.Act("Add a folder", null, AddFolder))]),
            IsFleet ? null : new TextBlock { Text = "Ansible is a trademark of Red Hat, Inc. Fleet is not affiliated with it.", Style = Paint.Style("Quiet"), FontSize = 12, TextWrapping = TextWrapping.Wrap, TextTrimming = TextTrimming.None },
        ]);
    }

    private StackPanel About(Ansible.Playbook book)
    {
        var about = book.About.Length > 0 ? book.About : book.Plays.Count > 0 ? $"Written for {string.Join(", ", book.Plays.Select(p => p.Hosts).Where(h => h.Length > 0).Distinct())}" : "";
        var all = new StackPanel { Margin = new Thickness(0, 0, 0, 18), Children = { Pane.Title(book.Heading) } };
        if (about.Length > 0) all.Children.Add(Pane.Words(about));
        if (!string.IsNullOrEmpty(book.Error)) all.Children.Add(Pane.Words(book.Error, "InkRed"));
        all.Children.Add(Pane.Acts(Pane.Act(IsFleet ? "Open to run or change it" : "Open to run it", null, () => main.OpenBook(Shown, book.Path), main.PrimaryStyle)));
        return all;
    }

    private StackPanel Folder(Ansible.LibraryFolder folder)
    {
        var top = new Grid { ColumnDefinitions = { new ColumnDefinition(), new ColumnDefinition { Width = GridLength.Auto } }, Children = { Cell.Text(folder.Name, "InkText") } };
        if (!folder.Own)
        {
            var remove = Pane.Act("Take off the list", null, () => Shown.RemoveFolder(folder.Path), "BareButton");
            AutomationProperties.SetName(remove, $"Take {folder.Name} off the list");
            Grid.SetColumn(remove, 1);
            top.Children.Add(remove);
        }
        var all = new StackPanel { Margin = new Thickness(0, 0, 0, 8), Children = { top, Pane.Code(folder.Path, "InkText3") } };
        if (!string.IsNullOrEmpty(folder.Error)) all.Children.Add(Pane.Words(folder.Error, "InkRed"));
        return all;
    }

    void IPart.Make() => Make();
    internal void Make()
    {
        (making, showsFolders, sheet.Picked) = (true, false, null);
        pane.Show();
        main.ShowSide();
    }

    private IEnumerable<UIElement?> NewBook()
    {
        var name = new TextBox { IsSpellCheckEnabled = false, PlaceholderText = "Release the shop" };
        AutomationProperties.SetName(name, "Name");
        var about = new TextBlock { Style = Paint.Style("Quiet"), TextWrapping = TextWrapping.Wrap, TextTrimming = TextTrimming.None, Margin = new Thickness(0, 5, 0, 0) };
        var starter = "";
        Button create = null!;
        void Check() => create.IsEnabled = starter.Length > 0 || name.Text.Trim().Length > 0;
        create = Pane.Act("Create", null, () =>
        {
            Model.Books.Create(name.Text.Trim() is { Length: > 0 } own ? own : Model.Books.Starters.First(s => s.Id == starter).Title, starter);
            making = false;
            main.ShowBook(Model.Books);
        }, "AccentButton");
        var from = Fields.Choice([new() { Id = "", Title = "An empty playbook" }, .. Model.Books.Starters.Select(s => new OfferChoice { Id = s.Id, Title = s.Title })], "", id =>
        {
            starter = id;
            var like = Model.Books.Starters.FirstOrDefault(s => s.Id == id);
            (about.Text, name.PlaceholderText) = (like?.About ?? "You add the steps yourself", like?.Title ?? "Release the shop");
            Check();
        }, "Begin with");
        about.Text = "You add the steps yourself";
        name.TextChanged += (_, _) => Check();
        name.Loaded += (_, _) => name.Focus(FocusState.Programmatic);
        Check();
        return [Pane.Title("New playbook"), Pane.Field("Name", name, above: 12), Pane.Field("Begin with", from, above: 14), about, Pane.Acts(create, Pane.Act("Cancel", null, () => { making = false; Show(); pane.Show(); main.FitDetails(); }, "BareButton"))];
    }

    // Before Ansible can work

    private string beforeShown = "";

    private void ShowBefore(Ansible.Status? status)
    {
        var now = !Shown.IsThere ? "old" : status is null ? "" : $"{status.Supported} {status.Installable} {status.Install.State} {status.Install.Log.Count} {status.Install.Error} {string.Join('|', status.Checks.Select(c => c.Name + c.Ok + c.Detail))}";
        if (now == beforeShown) return;
        beforeShown = now;
        var all = new StackPanel();
        before.Content = all;
        if (!Shown.IsThere) { all.Children.Add(Bars.Beginning("Playbooks need a newer Fleet", "Update the Fleet controller in Settings, and they show up here", Pane.Act("Settings", null, () => main.Go("settings")))); return; }
        if (status is null) return;
        if (!status.Supported)
        {
            // Ansible itself does not run on Windows; the Linux inside it can have it.
            all.Children.Add(Bars.Beginning("Ansible needs Linux or a Mac", IsThereFleet ? "Fleet’s own playbooks work here. Or let Windows hold a small Linux, and run Fleet with Ansible in it" : "Windows can hold a small Linux next to everything else. Fleet with Ansible runs in it", Pane.Act("About Linux on Windows", null, async () => await Windows.System.Launcher.LaunchUriAsync(new Uri("https://learn.microsoft.com/windows/wsl/about")))));
            return;
        }
        if (status.Install.State == "running")
        {
            all.Children.Add(Bars.Head("Installing Ansible"));
            // About as many lines as the installation prints.
            all.Children.Add(new ProgressBar { Maximum = 1, Value = Math.Min(0.96, status.Install.Log.Count / 34.0), Margin = new Thickness(20, 4, 20, 12), MaxWidth = 420, HorizontalAlignment = HorizontalAlignment.Left, Width = 420 });
            if (status.Install.Log.Count > 0) all.Children.Add(new Border { Margin = new Thickness(20, 0, 20, 0), Child = ServerMenu.Details(string.Join('\n', status.Install.Log)) });
            return;
        }
        all.Children.Add(Bars.Head("Before Ansible can work"));
        foreach (var check in status.Checks)
        {
            var (title, more) = check.Words(status.Installable);
            all.Children.Add(Line(new StatusSign { State = check.Ok ? JobState.Done : JobState.Pending }, title, more));
        }
        if (status.Install.Error is { Length: > 0 } error) all.Children.Add(Line(new StatusSign { Health = Health.Offline }, "The installation did not work", error));
        if (status.Installable) all.Children.Add(new Border { Margin = new Thickness(20, 16, 20, 0), Child = Pane.Act("Install Ansible", null, Model.Playbooks.Install, "AccentButton") });
    }

    private bool IsThereFleet => Model.Books.IsThere;

    private static Border Line(StatusSign sign, string text, string? more)
    {
        var words = new StackPanel { VerticalAlignment = VerticalAlignment.Center, Children = { new TextBlock { Text = text, Style = Paint.Style("Plain"), TextWrapping = TextWrapping.Wrap } } };
        if (!string.IsNullOrEmpty(more)) words.Children.Add(Pane.Words(more));
        Grid.SetColumn(words, 1);
        return new Border { MinHeight = 38, Padding = new Thickness(20, 8, 20, 9), BorderBrush = Paint.Brush("Line"), BorderThickness = new Thickness(0, 0, 0, 1), Child = new Grid { ColumnSpacing = 9, ColumnDefinitions = { new ColumnDefinition { Width = GridLength.Auto }, new ColumnDefinition() }, Children = { sign, words } } };
    }

    private async void AddFolder()
    {
        if (await new FolderPicker(main.AppWindow.Id) { CommitButtonText = "Choose" }.PickSingleFolderAsync() is { Path: var folder }) Shown.AddFolder(folder);
    }
}
