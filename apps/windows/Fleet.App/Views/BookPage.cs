// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

using System.ComponentModel;
using Fleet.App.Controls;
using Fleet.Core.Books;

namespace Fleet.App.Views;

/// <summary>
/// One playbook: its steps, and beside them where it runs, what it asks and the button that starts
/// it; or how its last run went, alone. While it is changed, the steps and the form of one of them.
/// </summary>
public sealed partial class BookPage : UserControl, IPlace, IDrawn
{
    private readonly MainWindow main = MainWindow.Current;
    private readonly ContentControl head = new() { HorizontalContentAlignment = HorizontalAlignment.Stretch, IsTabStop = false }, body = new() { HorizontalContentAlignment = HorizontalAlignment.Stretch, VerticalContentAlignment = VerticalAlignment.Stretch, IsTabStop = false }, side = new() { HorizontalContentAlignment = HorizontalAlignment.Stretch, IsTabStop = false };
    private readonly Sheet steps = new() { Called = "Steps" };
    private readonly FreePane pane;
    private readonly ServerPicker picker = new();
    /// <summary>What is made once and stands in every form.</summary>
    private readonly StackPanel where;
    private readonly TextBlock missing = new() { Style = Paint.Style("Quiet"), TextWrapping = TextWrapping.Wrap, TextTrimming = TextTrimming.None, Margin = new Thickness(0, 8, 0, 0) };
    private PlaybookModel books = null!;
    private RunView run = null!;
    private BookEditorView? editor;
    private Button? go, trial, save;
    private string? shownRun;
    private string shownHead = "";
    /// <summary>The next run is one that was begun here, however quickly it is over.</summary>
    private bool showsRun, begins;

    public BookPage()
    {
        pane = new(ShowGo);
        steps.Columns = new(new("step", "Step", 180, 0.6, sorts: false), new("action", "What it does", 180, 1, leaves: 1, sorts: false));
        Grid.SetRow(body, 1);
        Content = new Grid { RowDefinitions = { new RowDefinition { Height = GridLength.Auto }, new RowDefinition() }, Children = { head, body } };
        side.Content = pane;
        where = Pane.Field("Where", picker);
    }

    public FrameworkElement Details => side;
    /// <summary>A run needs all the room, and nothing is filled in while one looks at it.</summary>
    public bool HasDetails => editor is not null ? editor.HasSide : !ShowsRun && books?.Playbook is not null;
    public bool Needs => editor is null;
    public bool IsMaking => editor is not null;
    public void LetGo() => editor?.CloseSide();
    private bool ShowsRun => books?.Run is not null && showsRun;
    public bool Land() => body.Content switch { Sheet steps => steps.Enter(), RunView now => now.Land(), BookEditorView now => now.Land(), _ => false };

    private BookModel? Own => books as BookModel;
    /// <summary>For the pictures and the test.</summary>
    internal BookEditorView? Editor => editor;

    public void Come(object? what, bool isNew)
    {
        books = (PlaybookModel)what!;
        run = new RunView(books);
        picker.Chosen += books.Aim;
        books.PropertyChanged += Changed;
        showsRun = books.Run is { IsOver: false };
        shownRun = books.Run?.Id;
        Show();
    }

    public void Leave() => books.PropertyChanged -= Changed;

    public void Redraw()
    {
        shownHead = "";
        run.Redraw();
        Show();
    }

    private void Changed(object? sender, PropertyChangedEventArgs args)
    {
        // What just began is what one wants to see.
        if (books.Run?.Id != shownRun) { shownRun = books.Run?.Id; if (begins || books.Run is { IsOver: false }) showsRun = true; begins = false; }
        if (args.PropertyName == nameof(BookModel.Values)) Enable(); else Show();
    }

    public void ShowRun()
    {
        showsRun = true;
        Show();
    }

    private void Show()
    {
        // The steps, a run and the editor take each other's place.
        var (before, turned) = (body.Content, main.Turning(this));
        ShowBody();
        if (!ReferenceEquals(before, body.Content)) turned();
    }

    private void ShowBody()
    {
        if (Own?.Editor is { } changing) { ShowEditor(changing); return; }
        if (editor is not null) (editor, side.Content, shownHead) = (null, pane, "");
        var results = ShowsRun;
        ShowHead(results);
        if (results) { run.Show(); body.Content = run; }
        else if (Own?.Book is { IsBroken: false, Steps.Count: > 0 } book)
        {
            steps.Show([.. book.Steps.Select((s, i) => Row(s, i))]);
            body.Content = steps;
        }
        else ShowNothing();
        pane.Show();
        main.FitDetails();
    }

    private static SheetRow Row(BookStep step, int at) => new($"{at}", $"{step.Name} {step.Summary} {step.Undo}", $"Step {at + 1}: {step.Name}. {step.Summary}", () => [Cell.Text(step.Name, "InkText", strong: true), Cell.Tip(Cell.Text(step.Summary ?? ""), $"{step.Summary}\n{(step.Undo == true ? "Can be taken back" : "Cannot be taken back")}".Trim())]);

    private void ShowNothing()
    {
        var wrong = Own?.Book?.Error is { Length: > 0 } said ? said : books.Playbook?.Error ?? "";
        if (wrong.Length > 0) body.Content = Bars.Beginning("It cannot be run like this", wrong, Own?.Book is { IsBroken: true } ? Pane.Act("Put the file right", null, ShowFile) : null);
        else if (books is AnsibleModel && books.Playbook is { Plays.Count: > 0 } book)
        {
            var plays = new Sheet { Called = "Plays", Columns = new(new("play", "Play", 180, 1, sorts: false), new("hosts", "Hosts", 160, 0.4, sorts: false)) };
            plays.Show([.. book.Plays.Select((p, i) => new SheetRow($"{i}", p.Name + p.Hosts, $"{p.Name} on {p.Hosts}", () => [Cell.Text(p.Name.Length > 0 ? p.Name : $"Play {i + 1}", "InkText"), Cell.Text(p.Hosts)]))]);
            body.Content = plays;
        }
        else body.Content = books is BookModel && Own?.Book is null ? null : Bars.Beginning("Not run yet", "Try it without changes first. You see what it would do on every server");
    }

    private void ShowHead(bool results)
    {
        var title = books.Playbook?.Heading ?? "This playbook is gone";
        var (isOwn, hasRun, isOver) = (Own?.Book is not null, books.Run is not null, books.Run?.IsOver != false);
        var (going, waits, check) = (books.Run is { IsOver: false }, books.Run?.State == "waiting", books.Run?.Check == true);
        var now = $"{title} {isOwn} {Own?.Book?.IsBroken} {Own?.Book?.Own} {hasRun} {isOver} {waits} {check} {results}";
        if (now == shownHead) return;
        shownHead = now;
        List<FrameworkElement> acts = [];
        if (hasRun) acts.Add(Fields.Switch([new() { Id = "steps", Title = "Steps" }, new() { Id = "run", Title = isOver ? "Last run" : "This run" }], results ? "run" : "steps", id => { showsRun = id == "run"; Show(); }, "What is shown"));
        if (results && going && !waits) acts.Add(Pane.Act("Stop", null, books.Stop));
        // After a trial the real run is what one wants next. When something is missing, the form says what.
        if (results && !going && books.Playbook is not null) acts.Add(Pane.Act(check ? "Run it for real" : "Run it again", null, () => { if (Why is null) Start(false); else { showsRun = false; Show(); } }, "AccentButton"));
        if (isOwn)
        {
            if (Own!.Book is { IsBroken: false }) acts.Add(Pane.Act("Edit", null, Own.Edit));
            MenuFlyout Others()
            {
                var menu = new MenuFlyout { Placement = Microsoft.UI.Xaml.Controls.Primitives.FlyoutPlacementMode.BottomEdgeAlignedRight };
                var file = new MenuFlyoutItem { Text = "Show the file", Icon = new FontIcon { Glyph = "\uE8A5" } };
                file.Click += (_, _) => ShowFile();
                menu.Items.Add(file);
                if (Own?.Book is { Own: true })
                {
                    var delete = new MenuFlyoutItem { Text = "Delete…", Icon = new FontIcon { Glyph = "\uE74D" } };
                    delete.Click += (_, _) => Delete();
                    menu.Items.Add(delete);
                }
                return menu;
            }
            var more = Bars.Opens(new Button { Style = Paint.Style("QuietButton"), Padding = default, Width = 28, Height = 28, HorizontalContentAlignment = HorizontalAlignment.Center, Content = new FontIcon { Glyph = "\uE712", FontSize = 14 } }, Others);
            AutomationProperties.SetName(more, "More for this playbook");
            acts.Add(more);
        }
        head.Content = Bars.Head(title, "", acts);
    }

    // Beside it: where, with what, and go

    private void ShowGo()
    {
        if (books.Playbook is null) { pane.Say("", "gone", () => []); return; }
        var (book, now) = (Own?.Book, books.Run);
        picker.Now = books.Targets;
        var going = now is { IsOver: false } && now.State != "waiting";
        // Only made anew when something of it is another one, so that typing is never interrupted.
        var form = $"{books.Playbook.Path} {book?.Digest} {going} {now?.IsOver} {now?.Id}";
        pane.Say(books.Playbook.Path, form, () => Form(book, now, going));
        Enable();
    }

    private IEnumerable<UIElement?> Form(Book? book, Ansible.Run? now, bool going)
    {
        (go, trial) = (null, null);
        List<UIElement?> all = [];
        var about = book?.About is { Length: > 0 } own ? own : books.Playbook!.About;
        if (about.Length > 0) all.Add(new Border { Margin = new Thickness(0, 0, 0, 14), Child = Pane.Words(about) });
        if (going)
        {
            all.Add(Pane.Part("Servers", now!.Servers.Take(12).Select(s => Pane.Line(s, "", main.Model.Server(s)?.Group ?? "", go: () => main.Open(s)))));
            all.Add(Pane.Line(now.Check ? "Trial run" : "Run", "", Wording.Ago(now.CreatedAt, main.Model.Now)));
            all.Add(Pane.Acts(Pane.Act("Stop", null, books.Stop)));
            return all;
        }
        all.Add(where);
        if (book is not null && BookWords.Order(book.Rollout) is { Length: > 0 } order) all.Add(new TextBlock { Text = order, Style = Paint.Style("Quiet"), TextWrapping = TextWrapping.Wrap, TextTrimming = TextTrimming.None, Margin = new Thickness(0, 5, 0, 0) });
        foreach (var input in book?.Inputs ?? [])
        {
            FrameworkElement field = input.Secret.Length > 0 ? Pane.Words($"“{input.Secret}” from Fleet’s secrets")
                : input.Choices.Count > 0 ? Fields.Choice([.. input.Choices.Select(c => new OfferChoice { Id = c, Title = c })], Own!.Values.GetValueOrDefault(input.Name, ""), value => Own.Type(input.Name, value), input.Heading) : Fields.Text(Own!.Values.GetValueOrDefault(input.Name, ""), value => Own.Type(input.Name, value), input.Heading);
            all.Add(Pane.Field(input.Heading, field, input.About, above: 14));
        }
        if (books is AnsibleModel) all.Add(new Border { Margin = new Thickness(0, 14, 0, 0), Child = Fields.Toggle(main.Model.Playbooks.AsRoot, on => main.Model.Playbooks.AsRoot = on, "As root", "Ansible becomes root on the servers, which most changes need") });
        go = Pane.Act("Run", null, () => Start(false), "AccentButton");
        trial = Pane.Act("Try without changes", null, () => Start(true));
        ToolTipService.SetToolTip(trial, "Shows what it would do on every server, and does nothing of it");
        all.Add(Pane.Acts(go, trial));
        all.Add(missing);
        return all;
    }

    /// <summary>What has to be filled in before it can run.</summary>
    private string? Why => Own is not null ? Own.Missing : books.Targets.Count == 0 ? "Choose the servers first" : null;

    private void Enable()
    {
        var why = Why;
        if (go is not null) go.IsEnabled = why is null;
        if (trial is not null) trial.IsEnabled = why is null;
        missing.Text = why ?? "";
        missing.Visibility = missing.Text.Length > 0 && string.IsNullOrEmpty(books.Playbook?.Error) ? Visibility.Visible : Visibility.Collapsed;
    }

    private Task<bool> Confirm(string why) => main.Confirm("Run this playbook?", why, "Run it");
    private void Start(bool isTrial) { begins = true; books.Start(isTrial, Confirm); }

    // Changing it

    private void ShowEditor(BookEditor changing)
    {
        if (editor?.Editor != changing)
        {
            editor = new BookEditorView(Own!, changing);
            editor.Renamed += HeadOfEditor;
            (body.Content, side.Content) = (editor, editor.Side);
            HeadOfEditor();
            main.FitDetails();
        }
        else editor.Refresh();
    }

    private void HeadOfEditor()
    {
        var title = editor!.Editor.Title.Trim();
        save = Pane.Act("Save", null, Save, "AccentButton");
        save.KeyboardAccelerators.Add(new() { Key = Windows.System.VirtualKey.S, Modifiers = Windows.System.VirtualKeyModifiers.Control });
        ToolTipService.SetToolTip(save, "Save (Ctrl+S)");
        head.Content = Bars.Head(title.Length > 0 ? title : "New playbook", "", Pane.Act("Cancel", null, Cancel, "BareButton"), save);
        shownHead = "";
    }

    private async void Save()
    {
        if (Own?.Editor is null || save is not { } button) return;
        button.IsEnabled = false;
        try { if (await Own!.Save(main.Confirm)) main.Model.Notice = new("Saved"); else editor?.ShowProblems(); }
        finally { button.IsEnabled = true; }
    }

    private async void Cancel()
    {
        if (Own?.Editor is not { } changing) return;
        if (changing.IsChanged && !await main.Confirm("Throw your changes away?", "The playbook is again as it was before you began.", "Throw them away")) return;
        Own.Discard();
    }

    /// <summary>The file as it is, for those who want to see or write it themselves.</summary>
    private async void ShowFile() { if (Own?.Book is { } book) await main.EditText(book.Name, book.Text, book.Error, text => Own.Save(book, text)); }

    private async void Delete()
    {
        if (Own?.Book is not { } book || !await main.Confirm($"Delete “{book.Heading}”?", "The playbook is gone for good. What it did on your servers stays.", "Delete")) return;
        Own.Delete();
        main.Go("playbooks");
    }
}
