// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

using System.Collections.ObjectModel;
using System.Globalization;
using System.Text.Json.Nodes;
using Fleet.App.Controls;
using Fleet.Core.Books;
using Microsoft.UI.Xaml.Controls.Primitives;
using Microsoft.UI.Xaml.Input;
using Microsoft.Windows.Storage.Pickers;
using Windows.System;
using Problem = Fleet.Core.Books.Problem;

namespace Fleet.App.Views;

/// <summary>A step in the list of the editor.</summary>
internal sealed partial class StepLine : UserControl, IDrawn
{
    private readonly BookEditorView owner;

    public StepLine(BookEditorView owner, StepDraft step)
    {
        (this.owner, Step) = (owner, step);
        Height = 37;
        Refresh([]);
    }

    public StepDraft Step { get; }
    private IReadOnlyList<Problem> problems = [];

    public void Redraw() => Refresh(problems);

    /// <summary>What it is now, or what is wrong with it.</summary>
    public void Refresh(IReadOnlyList<Problem> wrong)
    {
        problems = wrong;
        var said = wrong.Count > 0 ? wrong[0].Text == "This is needed" ? "Something is missing here" : wrong[0].Text : owner.Editor.Summary(Step);
        var cells = new FrameworkElement[] { Cell.Named(new StatusSign { Health = wrong.Count > 0 ? Health.Offline : Health.Ok }, Step.Name), Cell.Text(said, wrong.Count > 0 ? "InkRed" : "InkText2"), Cell.Text(owner.Books.Catalog?.Kind(Step.Kind)?.Title ?? Step.Kind, "InkText3") };
        var line = new Cells { Columns = owner.Columns, Height = 37 };
        foreach (var cell in cells) line.Children.Add(cell);
        Content = line;
        AutomationProperties.SetName(this, $"{Step.Name}. {said}");
    }
}

/// <summary>
/// Makes a playbook by picking steps. Everything is a question with something to fill in, beside
/// the list; how it is written down in the file is nobody's business here.
/// </summary>
public sealed partial class BookEditorView : UserControl, IDrawn
{
    private readonly MainWindow main = MainWindow.Current;
    private readonly ObservableCollection<StepLine> rows = [];
    private readonly ListView list = new() { CanDragItems = true, CanReorderItems = true, AllowDrop = true, SelectionMode = ListViewSelectionMode.Single, ItemContainerStyle = Paint.Style("OpenRow"), ItemContainerTransitions = [] };
    private readonly TextBlock general = new() { Style = Paint.Style("FieldError"), Margin = new Thickness(32, 0, 32, 8), Visibility = Visibility.Collapsed };
    private readonly ContentControl head = new() { HorizontalContentAlignment = HorizontalAlignment.Stretch, IsTabStop = false };
    private readonly StackPanel side = new();
    /// <summary>While there are no steps: everything one can begin with, and what it is for.</summary>
    private readonly ScrollViewer nothing = new() { Style = Paint.Style("PageScroller") };
    private readonly TableHead names;
    private Dictionary<string, FieldError> errors = [];
    /// <summary>What is missing is only said once somebody has wanted to save; nobody likes red before they began.</summary>
    private bool judges, showsOwnWay, showsOptions, filling;
    /// <summary>What goes for the whole playbook stands beside the steps: only when somebody wants it, or when something is wrong there.</summary>
    private bool settles;
    private int openInput = -1;
    private string shape = "";

    public BookEditorView(BookModel books, BookEditor editor)
    {
        (Books, Editor) = (books, editor);
        Columns = new(new("step", "Step", 170, 0.6, sorts: false), new("does", "What it does", 150, 1, leaves: 1, sorts: false), new("kind", "Kind", 120, 0.2, sorts: false));
        AutomationProperties.SetName(list, "Steps");
        foreach (var step in editor.Steps) rows.Add(new StepLine(this, step));
        list.ItemsSource = rows;
        list.SelectionChanged += (_, _) => { if (!filling) { showsOptions = false; ShowSide(); } };
        list.DragItemsCompleted += (_, _) => { Editor.Arrange([.. rows.Select(r => r.Step)]); Changed(null); };
        list.PreviewKeyDown += Key;
        list.ContextRequested += (_, args) => { if ((args.OriginalSource as FrameworkElement) is { } from && Line(from) is { } line) { list.SelectedItem = line; Menu(line).ShowAt(from); args.Handled = true; } };
        list.ContainerContentChanging += (_, args) => { if (args.Item is StepLine line) AutomationProperties.SetName(args.ItemContainer, AutomationProperties.GetName(line)); };
        Motion.Follow(list);
        var columns = new TableHead { Columns = Columns };
        names = columns;
        foreach (var part in new FrameworkElement[] { list, nothing }) Grid.SetRow(part, 3);
        Grid.SetRow(general, 1);
        Grid.SetRow(columns, 2);
        Content = new Grid { RowDefinitions = { new RowDefinition { Height = GridLength.Auto }, new RowDefinition { Height = GridLength.Auto }, new RowDefinition { Height = GridLength.Auto }, new RowDefinition() }, Children = { head, general, columns, list, nothing } };
        ShowHead();
        ShowSide();
    }

    internal BookModel Books { get; }
    internal BookEditor Editor { get; }
    internal Columns Columns { get; }
    /// <summary>The form beside the list: of the step that is picked, or of the playbook itself.</summary>
    public FrameworkElement Side => side;
    public bool HasSide => settles || list.SelectedItem is StepLine;

    /// <summary>Nothing beside the steps any more. What was typed stays.</summary>
    public void CloseSide()
    {
        settles = false;
        list.SelectedItem = null;
        ShowSide();
    }

    /// <summary>What goes for the whole playbook, instead of one of its steps.</summary>
    private void ShowSettings()
    {
        list.SelectedItem = null;
        settles = true;
        ShowSide();
    }
    /// <summary>The playbook has another name now.</summary>
    public event Action? Renamed;

    public void Redraw() { (shape, nothing.Content) = ("", null); ShowHead(); ShowSide(); }

    /// <summary>Takes the focus to the steps, or to where the first one comes from.</summary>
    public bool Land() => rows.Count > 0 ? (list.ContainerFromItem(list.SelectedItem ?? rows[0]) as Control)?.Focus(FocusState.Programmatic) == true : adds?.Focus(FocusState.Programmatic) == true;
    private Button? adds;

    /// <summary>Something outside has changed, such as the names of the secrets or what the daemon says about it.</summary>
    public void Refresh() => Judge();

    private static StepLine? Line(DependencyObject? from)
    {
        for (; from is not null; from = Microsoft.UI.Xaml.Media.VisualTreeHelper.GetParent(from)) if (from is StepLine line) return line; else if (from is ListViewItem { Content: StepLine inside }) return inside;
        return null;
    }

    private void ShowHead()
    {
        (names.Visibility, nothing.Visibility) = rows.Count > 0 ? (Visibility.Visible, Visibility.Collapsed) : (Visibility.Collapsed, Visibility.Visible);
        List<FrameworkElement> acts = [];
        if (rows.Count > 0)
        {
            var add = Pane.Act("Add a step", null, () => { });
            Bars.Opens(add, Kinds);
            acts = [add];
            (adds, nothing.Content) = (add, null);
        }
        else nothing.Content ??= FirstStep();
        acts.Insert(0, Pane.Act("Playbook settings", null, ShowSettings, "BareButton"));
        if (Editor.Removed is { } removed) acts.Insert(0, Pane.Act($"Bring “{removed.Name}” back", null, Restore, "BareButton"));
        head.Content = Bars.Head("Steps", rows.Count > 0 ? $"{rows.Count}" : "", acts);
    }

    private StackPanel FirstStep()
    {
        var all = new StackPanel { Children = { new StackPanel { Margin = new Thickness(32, 16, 32, 18), MaxWidth = 560, HorizontalAlignment = HorizontalAlignment.Left, Spacing = 4, Children = { Pane.Title("What should happen first?"), Pane.Words("A playbook does its steps one after the other, on every server you choose. Fleet looks first what is right already and leaves that alone") } } } };
        adds = null;
        foreach (var kind in Books.Catalog?.Steps ?? [])
        {
            var words = new StackPanel { Children = { new TextBlock { Text = kind.Title, Style = Paint.Style("RowName") }, new TextBlock { Text = kind.About, Style = Paint.Style("Quiet"), TextWrapping = TextWrapping.Wrap, TextTrimming = TextTrimming.None } } };
            Grid.SetColumn(words, 1);
            var row = new Button
            {
                Style = Paint.Style("QuietButton"), CornerRadius = default, HorizontalAlignment = HorizontalAlignment.Stretch, HorizontalContentAlignment = HorizontalAlignment.Stretch, Padding = new Thickness(32, 8, 32, 9),
                Content = new Grid { ColumnSpacing = 14, ColumnDefinitions = { new ColumnDefinition { Width = GridLength.Auto }, new ColumnDefinition() }, Children = { new FontIcon { Glyph = "\uE710", FontSize = 12, Foreground = Paint.Brush("InkText3") }, words } },
            };
            AutomationProperties.SetName(row, $"Begin with: {kind.Title}");
            AutomationProperties.SetHelpText(row, kind.About);
            row.Click += (_, _) => Add(kind.Kind);
            adds ??= row;
            all.Children.Add(new Border { BorderBrush = Paint.Brush("Line"), BorderThickness = new Thickness(0, 1, 0, 0), Child = row });
        }
        return all;
    }

    // Steps

    /// <summary>All kinds of steps the daemon knows, each with what it is good for.</summary>
    private Flyout Kinds()
    {
        var all = new StackPanel { Width = 360 };
        var look = new Style(typeof(FlyoutPresenter)) { BasedOn = Paint.Style("DefaultFlyoutPresenterStyle") };
        look.Setters.Add(new Setter(PaddingProperty, new Thickness(6)));
        look.Setters.Add(new Setter(MaxHeightProperty, 620.0));
        var flyout = new Flyout { Content = all, FlyoutPresenterStyle = look, Placement = FlyoutPlacementMode.BottomEdgeAlignedRight };
        flyout.Opening += (_, _) => all.RequestedTheme = ActualTheme;
        foreach (var kind in Books.Catalog?.Steps ?? [])
        {
            var row = new Button
            {
                Style = Paint.Style("QuietButton"), HorizontalAlignment = HorizontalAlignment.Stretch, HorizontalContentAlignment = HorizontalAlignment.Stretch, Padding = new Thickness(10, 6, 10, 7),
                Content = new StackPanel { Children = { new TextBlock { Text = kind.Title, Style = Paint.Style("RowName") }, new TextBlock { Text = kind.About, Style = Paint.Style("Quiet"), TextWrapping = TextWrapping.Wrap, TextTrimming = TextTrimming.None } } },
            };
            AutomationProperties.SetName(row, $"{kind.Title}. {kind.About}");
            row.Click += (_, _) => { flyout.Hide(); Add(kind.Kind); };
            all.Children.Add(row);
        }
        return flyout;
    }

    /// <summary>A new step at the end, with its form open.</summary>
    internal StepLine Add(string kind)
    {
        var row = new StepLine(this, Editor.Add(kind));
        rows.Add(row);
        ShowHead();
        list.SelectedItem = row;
        Changed(row);
        main.ShowSide();
        DispatcherQueue.TryEnqueue(() => { list.ScrollIntoView(row); (FocusManager.FindFirstFocusableElement(side) as Control)?.Focus(FocusState.Programmatic); });
        return row;
    }

    /// <summary>For the pictures: the settings of the playbook, with a question.</summary>
    internal void Settle(bool own)
    {
        showsOwnWay = own;
        if (Editor.Inputs.Count == 0) Editor.Inputs.Add(new BookInput { Label = "Which version?", Name = "version", Required = true });
        openInput = 0;
        ShowSettings();
    }

    /// <summary>For the pictures.</summary>
    internal void Open(int step) => list.SelectedItem = rows[step];

    private MenuFlyout Menu(StepLine row)
    {
        var menu = new MenuFlyout();
        void Add(string text, string glyph, Action action, string keys = "")
        {
            var item = new MenuFlyoutItem { Text = text, Icon = new FontIcon { Glyph = glyph }, KeyboardAcceleratorTextOverride = keys };
            item.Click += (_, _) => action();
            menu.Items.Add(item);
        }
        Add("Move up", "\uE70E", () => Move(row, -1), "Alt+Up");
        Add("Move down", "\uE70D", () => Move(row, 1), "Alt+Down");
        Add("Repeat below", "\uE8C8", () => { var again = new StepLine(this, Editor.Repeat(row.Step)); rows.Insert(rows.IndexOf(row) + 1, again); list.SelectedItem = again; Changed(null); });
        menu.Items.Add(new MenuFlyoutSeparator());
        Add("Remove", "\uE74D", () => Remove(row), "Del");
        return menu;
    }

    private void Key(object sender, KeyRoutedEventArgs args)
    {
        if (list.SelectedItem is not StepLine row) return;
        var alt = Microsoft.UI.Input.InputKeyboardSource.GetKeyStateForCurrentThread(VirtualKey.Menu).HasFlag(global::Windows.UI.Core.CoreVirtualKeyStates.Down);
        if (alt && args.Key is (VirtualKey.Up or VirtualKey.Down)) Move(row, args.Key == VirtualKey.Up ? -1 : 1);
        else if (args.Key == VirtualKey.Delete) Remove(row);
        else if (args.Key == VirtualKey.Escape) list.SelectedItem = null;
        else return;
        args.Handled = true;
    }

    internal void Move(StepLine row, int by)
    {
        var to = rows.IndexOf(row) + by;
        if (to < 0 || to >= rows.Count || !Editor.Move(row.Step, to)) return;
        filling = true;
        rows.Move(rows.IndexOf(row), to);
        list.SelectedItem = row;
        filling = false;
        Changed(null);
        DispatcherQueue.TryEnqueue(() => (list.ContainerFromItem(row) as Control)?.Focus(FocusState.Programmatic));
    }

    private void Remove(StepLine row)
    {
        var at = rows.IndexOf(row);
        Editor.Remove(row.Step);
        rows.Remove(row);
        list.SelectedItem = rows.Count > 0 ? rows[Math.Min(at, rows.Count - 1)] : null;
        Changed(null);
    }

    private void Restore()
    {
        if (Editor.Restore() is not { } step) return;
        var row = new StepLine(this, step);
        rows.Insert(Editor.Steps.ToList().IndexOf(step), row);
        list.SelectedItem = row;
        Changed(null);
    }

    /// <summary>A step says something else now; null when the order did.</summary>
    internal void Changed(StepLine? row)
    {
        if (row is null) ShowHead();
        if (list.SelectedItem is StepLine) ShowSide();
        Judge();
    }

    /// <summary>Copies a file of this computer beside the playbook, for the step that puts it on a server.</summary>
    private async Task<string?> BringFile()
    {
        var picker = new FileOpenPicker(main.AppWindow.Id) { CommitButtonText = "Choose" };
        picker.FileTypeFilter.Add("*");
        return await picker.PickSingleFileAsync() is { Path: { Length: > 0 } file } ? await Books.BringFile(file) : null;
    }

    // What is wrong

    /// <summary>Somebody wanted to save it: says everything, and goes to the first.</summary>
    public void ShowProblems()
    {
        judges = true;
        if (Editor.Problems() is [var first, ..])
        {
            if (first.Step is { } at)
            {
                list.SelectedItem = rows[at];
                showsOptions = showsOptions || first.Field == "name" || IsOption(rows[at].Step, first.Field);
            }
            else
            {
                list.SelectedItem = null;
                // Without any step the first one is what is missing, and that is asked for in the middle.
                settles = rows.Count > 0 || first.Field == "title" || first.Field.Contains('.');
                if (first.Field.StartsWith("rollout.", StringComparison.Ordinal)) showsOwnWay = true;
                if (first.Field.StartsWith("inputs.", StringComparison.Ordinal) && int.TryParse(first.Field.Split('.')[1], NumberStyles.None, CultureInfo.InvariantCulture, out var input)) openInput = input;
            }
            shape = "";
            ShowSide();
            main.ShowSide();
        }
        Judge();
    }

    private bool IsOption(StepDraft step, string field) => Books.Catalog is { } catalog && (catalog.Options.Any(o => o.Id == field) || catalog.Kind(step.Kind)?.Fields.Find(f => f.Id == field) is { } own && IsExtra(own));

    private void Judge()
    {
        IReadOnlyList<Problem> problems = judges ? Editor.Problems() : [];
        for (var i = 0; i < rows.Count; i++) rows[i].Refresh([.. problems.Where(p => p.Step == i)]);
        var at = list.SelectedItem is StepLine open ? rows.IndexOf(open) : (int?)null;
        foreach (var (field, error) in errors) error.Text = problems.FirstOrDefault(p => p.Step == at && p.Field == field)?.Text;
        // What the daemon does not say a place for, and that there is no step at all.
        var rest = problems.FirstOrDefault(p => p.Step is null && (at is not null || !errors.ContainsKey(p.Field)));
        general.Text = rest?.Text ?? "";
        general.Visibility = rest is null ? Visibility.Collapsed : Visibility.Visible;
    }

    // The form

    private void ShowSide()
    {
        if (list.SelectedItem is StepLine row) { settles = false; ShowStep(row); }
        else if (settles) ShowBook();
        else { shape = ""; side.Children.Clear(); errors = []; }
        Judge();
        main.FitDetails();
    }

    private StackPanel With(string field, FrameworkElement item) => new() { Margin = new Thickness(0, 0, 0, 14), Children = { item, (errors[field] = new FieldError()) } };

    /// <summary>The questions of a step. The form is only made anew when other questions belong into it, so that typing is never interrupted.</summary>
    private void ShowStep(StepLine row)
    {
        var step = row.Step;
        var parts = Editor.Form(step);
        var now = $"{step.Number} {string.Join(' ', parts.Select(p => p.Group is null ? p.Fields[0].Id : Editor.Picked(step, p).Id))} {showsOptions} {(showsOptions ? string.Join(' ', Editor.Earlier(step)) : "")}";
        if (now == shape) return;
        shape = now;
        side.Children.Clear();
        errors = [];
        var kind = Books.Catalog?.Kind(step.Kind);
        side.Children.Add(Pane.Title(kind?.Title ?? step.Kind));
        if (kind?.About is { Length: > 0 } about) side.Children.Add(new Border { Margin = new Thickness(0, 1, 0, 14), Child = Pane.Words(about) });
        foreach (var part in parts)
        {
            if (part.Group is null) { if (showsOptions || !IsExtra(part.Fields[0])) Ask(row, part.Fields[0], isOption: false); continue; }
            var picked = Editor.Picked(step, part);
            side.Children.Add(new Border
            {
                Margin = new Thickness(0, 0, 0, 8),
                Child = Fields.Choice([.. part.Fields.Select(f => new OfferChoice { Id = f.Id, Title = f.Title })], picked.Id, id => { Editor.Pick(step, part, part.Fields.First(f => f.Id == id)); Changed(row); }, "Which of these"),
            });
            Ask(row, picked, isOption: false, withLabel: false);
        }
        // A name of its own is only needed where the usual one says too little.
        var name = Fields.Text(step.IsNamed ? step.Name : "", _ => { }, "Name of the step", step.Name);
        name.LostFocus += (_, _) => { if (name.Text != (step.IsNamed ? step.Name : "")) { Editor.Rename(step, name.Text); name.PlaceholderText = step.Name; Changed(row); } };
        if (showsOptions || step.IsNamed) side.Children.Add(With("name", Pane.Field("Name of the step", name)));
        var used = Editor.OptionsUsed(step) + parts.Count(p => p.Group is null && IsExtra(p.Fields[0]) && !step.Fields[p.Fields[0].Id].IsEmpty());
        var options = Pane.Act(showsOptions ? "Fewer options" : used > 0 ? $"More options, {used} in use" : "More options", null, () => { showsOptions = !showsOptions; ShowSide(); }, "BareButton");
        options.Margin = new Thickness(-8, 0, 0, 14);
        if (!showsOptions) side.Children.Add(options);
        if (showsOptions) foreach (var option in Books.Catalog?.Options ?? []) Ask(row, option, isOption: true);
        if (showsOptions) side.Children.Add(options);
        if (Editor.Undo(step) is { } undo) side.Children.Add(new TextBlock { Text = undo, Style = Paint.Style("Quiet"), TextWrapping = TextWrapping.Wrap, TextTrimming = TextTrimming.None, Margin = new Thickness(0, 0, 0, 14) });
        side.Children.Add(Pane.Act("Delete the step", null, () => Remove(row), "GraveButton"));
    }

    /// <summary>What most people leave alone comes with the options.</summary>
    private static bool IsExtra(StepField field) => field.Optional && field.Kind is ("text" or "toggle" or "command");

    private void Ask(StepLine row, StepField field, bool isOption, bool withLabel = true)
    {
        var box = Fields.For(field, BookEditor.Value(row.Step, field, isOption), value =>
        {
            // What is so anyway need not be written down.
            var isUsual = field.Default is not null && JsonNode.DeepEquals(value, field.Default);
            var isOff = field.Kind == "toggle" && field.Default is null && !value.Flag();
            Editor.Set(row.Step, field, isUsual || isOff ? null : value, isOption);
            Changed(row);
        }, Editor.Earlier(row.Step), BringFile);
        var help = field.Kind == "toggle" ? "" : field.About ?? "";
        side.Children.Add(With(field.Id, field.Kind == "toggle" ? box : withLabel ? Pane.Field(field.Title, box, help) : help.Length > 0 ? new StackPanel { Spacing = 5, Children = { box, new TextBlock { Text = help, Style = Paint.Style("Quiet"), TextWrapping = TextWrapping.Wrap, TextTrimming = TextTrimming.None } } } : box));
    }

    // The playbook itself: what it is, what it asks, and in which order

    private void ShowBook()
    {
        shape = "";
        side.Children.Clear();
        errors = [];
        side.Children.Add(new Border { Margin = new Thickness(0, 0, 0, 12), Child = Pane.Title("Playbook settings") });
        side.Children.Add(With("title", Pane.Field("Name", Fields.Text(Editor.Title, value => { Editor.Title = value; Tell("title"); Renamed?.Invoke(); }, "Name of the playbook"))));
        var about = Fields.Text(Editor.About, value => { Editor.About = value; Tell("about"); }, "What it does", "In a sentence, for whoever runs it later");
        (about.TextWrapping, about.MaxHeight) = (TextWrapping.Wrap, 120);
        side.Children.Add(With("about", Pane.Field("What it does", about)));
        ShowWhere();
        ShowInputs();
    }

    private void Tell(string field)
    {
        Editor.Forgive(field);
        Judge();
    }

    private void ShowInputs()
    {
        side.Children.Add(Heading("What it asks before each run"));
        side.Children.Add(new Border { Margin = new Thickness(0, 0, 0, 10), Child = Pane.Words("Such as the version to install. In a step, its name in double braces stands for the answer") });
        var all = new StackPanel { Margin = new Thickness(0, 0, 0, 14), Spacing = 6 };
        for (var i = 0; i < Editor.Inputs.Count; i++) all.Children.Add(Input(i));
        all.Children.Add(Pane.Act("Add a question", null, () => { Editor.Inputs.Add(new BookInput { Required = true }); openInput = Editor.Inputs.Count - 1; ShowSide(); }));
        side.Children.Add(all);
    }

    private Border Input(int at)
    {
        var input = Editor.Inputs[at];
        string Field(string name) => $"inputs.{at}.{name}";
        var title = new TextBlock { Text = input.Heading.Length > 0 ? input.Heading : "New question", Style = Paint.Style("RowName") };
        var top = new Button { Style = Paint.Style("QuietButton"), HorizontalAlignment = HorizontalAlignment.Stretch, HorizontalContentAlignment = HorizontalAlignment.Left, Padding = new Thickness(11, 6, 11, 7), Content = title };
        AutomationProperties.SetName(top, $"Question {title.Text}");
        top.Click += (_, _) => { openInput = openInput == at ? -1 : at; ShowSide(); };
        var panel = new StackPanel { Children = { top } };
        var box = new Border { Style = Paint.Style("FieldBox"), Padding = new Thickness(0), Child = panel };
        if (openInput != at) return box;

        var form = new StackPanel { Margin = new Thickness(11, 4, 11, 8) };
        panel.Children.Add(form);
        form.Children.Add(With(Field("label"), Pane.Field("Question", Fields.Text(input.Label, value => { input.Label = value; title.Text = input.Heading; Tell(Field("label")); }, "Question", "Which version?"))));
        var stands = new ContentControl { IsTabStop = false };
        void Stands()
        {
            if (input.Name.Length == 0) { stands.Content = null; return; }
            var text = $"{{{{{input.Name}}}}}";
            var copy = Inputs.Copy(text, "Copy", "BareButton");
            AutomationProperties.SetName(copy, "Copy what stands for the answer");
            var code = Pane.Code(text, "InkText2");
            code.VerticalAlignment = VerticalAlignment.Center;
            stands.Content = new StackPanel { Orientation = Orientation.Horizontal, Spacing = 4, Children = { code, copy } };
        }
        Stands();
        form.Children.Add(With(Field("name"), new StackPanel { Children = { Pane.Field("Name in the steps", Fields.Text(input.Name, value => { input.Name = value.Trim(); title.Text = input.Heading; Stands(); Tell(Field("name")); }, "Name in the steps", "version")), stands } }));
        if (Books.Secrets.Count > 0 || input.Secret.Length > 0)
            form.Children.Add(With(Field("secret"), Pane.Field("Or take a stored secret", Fields.List([new OfferChoice { Id = "", Title = "No, ask me" }, .. Books.Secrets.Union(input.Secret.Length > 0 ? [input.Secret] : []).Select(s => new OfferChoice { Id = s, Title = $"The secret “{s}”" })], input.Secret, id => { input.From(id); Tell(Field("secret")); DispatcherQueue.TryEnqueue(ShowSide); }, "Stored secret"))));
        if (input.Secret.Length == 0)
        {
            form.Children.Add(With(Field("choices"), Pane.Field("Only one of these", Fields.Text(string.Join(", ", input.Choices), value => { input.Choices = [.. value.Split(',', StringSplitOptions.RemoveEmptyEntries | StringSplitOptions.TrimEntries)]; Tell(Field("choices")); }, "Only one of these", "stable, beta"))));
            form.Children.Add(With(Field("default"), Pane.Field("Usual answer", Fields.Text(input.Default, value => { input.Usually(value); Tell(Field("default")); }, "Usual answer"), input.Default.Length > 0 || input.Required ? "Empty: it has to be answered before each run" : "Empty: it can stay unanswered")));
        }
        var remove = Pane.Act("Remove this question", null, () => { Editor.Inputs.RemoveAt(at); openInput = -1; ShowSide(); }, "BareButton");
        remove.Margin = new Thickness(-8, 0, 0, 0);
        form.Children.Add(remove);
        return box;
    }

    private static TextBlock Heading(string text) => new() { Text = text, Style = Paint.Style("Section"), Margin = new Thickness(0, 6, 0, 10) };

    /// <summary>On which servers, in which order, and what happens when something fails there.</summary>
    private void ShowWhere()
    {
        var order = Editor.Rollout;
        // Once it is a way of one's own it stays that until somebody chooses another.
        showsOwnWay |= order.Way() == RolloutWay.Own;
        side.Children.Add(Heading("Where and how it runs"));
        side.Children.Add(With("hosts", Pane.Field("On which servers", Fields.Text(Editor.Hosts, value => { Editor.Hosts = value; Tell("hosts"); }, "On which servers", "Tags, such as role=web"), "Left empty, you choose them each time")));

        var about = new TextBlock { Style = Paint.Style("Quiet"), TextWrapping = TextWrapping.Wrap, TextTrimming = TextTrimming.None, Margin = new Thickness(0, 5, 0, 0) };
        var numbers = new ContentControl { IsTabStop = false, HorizontalContentAlignment = HorizontalAlignment.Stretch };
        void Show()
        {
            var way = showsOwnWay ? RolloutWay.Own : order.Way();
            about.Text = way.About();
            foreach (var field in new[] { "rollout.first", "rollout.pause" }) errors.Remove(field);
            numbers.Content = way == RolloutWay.Own ? ByNumbers() : null;
            Judge();
        }
        var list = Fields.List([.. RolloutWays.Known.Select(k => new OfferChoice { Id = $"{k.Way}", Title = k.Words })], $"{(showsOwnWay ? RolloutWay.Own : order.Way())}", id =>
        {
            var way = Enum.Parse<RolloutWay>(id);
            showsOwnWay = way == RolloutWay.Own;
            order.Go(way);
            foreach (var field in new[] { "rollout.first", "rollout.at_once", "rollout.pause", "rollout.stop_after" }) Editor.Forgive(field);
            Show();
        }, "With several servers");
        list.HorizontalAlignment = HorizontalAlignment.Stretch;
        side.Children.Add(With("rollout.at_once", new StackPanel { Children = { Pane.Field("With several servers", list), about, numbers } }));

        side.Children.Add(With("rollout.stop_after", Pane.Field("If something goes wrong", new StackPanel
        {
            Children =
            {
                Inputs.Tick("Leave the other servers alone", order.StopAfter == 1, on => { order.StopAfter = on ? 1 : null; Tell("rollout.stop_after"); Show(); }),
                Inputs.Tick("Take back what was done on that server", Editor.OnFail == "rollback", on => { Editor.OnFail = on ? "rollback" : "stop"; Tell("on_fail"); }),
            },
        })));
        Show();
    }

    /// <summary>Any order, by its numbers.</summary>
    private StackPanel ByNumbers()
    {
        var order = Editor.Rollout;
        var (at, isShare) = BookWords.AtOnce(order.AtOnce);
        void SetAtOnce() { order.AtOnce = at == 1 && !isShare ? null : isShare ? JsonValue.Create($"{at}%") : JsonValue.Create(at); Tell("rollout.at_once"); }
        var unit = Fields.List([new() { Id = "servers", Title = "servers" }, new() { Id = "share", Title = "% of them" }], isShare ? "share" : "servers", id => { isShare = id == "share"; SetAtOnce(); }, "At once, unit");
        unit.MinWidth = 120;
        var form = new StackPanel { Margin = new Thickness(0, 12, 0, 0) };
        form.Children.Add(With("rollout.first", Pane.Field("These many first, alone", Fields.Number(order.First, value => { order.First = value is > 0 ? value : null; Tell("rollout.first"); }, "These many first"))));
        form.Children.Add(new Border { Margin = new Thickness(0, 0, 0, 14), Child = Pane.Field("Then at once", new StackPanel { Orientation = Orientation.Horizontal, Spacing = 8, Children = { Fields.Number(at, value => { at = Math.Max(1, value ?? 1); SetAtOnce(); }, "At once", 1), unit } }) });
        form.Children.Add(With("rollout.pause", Pane.Field("With a pause between them of", Fields.Duration(order.Pause ?? "", value => { order.Pause = value.Length > 0 ? value : null; Tell("rollout.pause"); }, "Pause"))));
        // More than one that may fail is rare; whoever has written that down sees it here.
        if (order.StopAfter > 1) form.Children.Add(Pane.Field("Stop when this many have failed", Fields.Number(order.StopAfter, value => { order.StopAfter = value is > 0 ? value : null; Tell("rollout.stop_after"); }, "Stop when this many have failed")));
        return form;
    }
}
