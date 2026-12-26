// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

using System.Collections.ObjectModel;
using System.Globalization;
using System.Text.Json.Nodes;
using Fleet.App.Controls;
using Fleet.Core.Books;
using Problem = Fleet.Core.Books.Problem;
using Microsoft.Windows.Storage.Pickers;

namespace Fleet.App.Views;

/// <summary>
/// Makes a playbook by picking steps. Everything is a question with something to fill in; how
/// it is written down in the file is nobody's business here.
/// </summary>
public sealed partial class BookEditorView : UserControl
{
    private readonly MainWindow main = MainWindow.Current;
    private readonly ObservableCollection<StepRow> rows = [];
    private readonly Dictionary<string, FieldError> errors = [];
    /// <summary>What is missing is only said once somebody has wanted to save; nobody likes red before they began.</summary>
    private bool judges;
    private bool showsOrder;
    private int openInput = -1;

    public BookEditorView(BookModel books, BookEditor editor)
    {
        (Books, Editor) = (books, editor);
        InitializeComponent();
        foreach (var step in editor.Steps) rows.Add(new StepRow(this, step));
        List.ItemsSource = rows;
        AddButton.Flyout = Kinds();
        ShowSide();
        Mark();
        SizeChanged += (_, args) =>
        {
            var narrow = args.NewSize.Width < 860;
            Columns.ColumnDefinitions[1].Width = new GridLength(narrow ? 0 : 340);
            Columns.ColumnSpacing = narrow ? 0 : 84;
            Grid.SetColumn(Side, narrow ? 0 : 1);
            Grid.SetRow(Side, narrow ? 1 : 0);
        };
    }

    internal BookModel Books { get; }
    internal BookEditor Editor { get; }
    /// <summary>The playbook has another name now.</summary>
    public event Action? Renamed;

    /// <summary>Something outside has changed, such as the names of the secrets or what the daemon says about it.</summary>
    public void Refresh() => Judge();

    // Steps

    /// <summary>All kinds of steps the daemon knows, each with what it is good for.</summary>
    private Flyout Kinds()
    {
        var list = new StackPanel { Width = 400, Spacing = 2 };
        var look = new Style(typeof(FlyoutPresenter)) { BasedOn = Paint.Style("DefaultFlyoutPresenterStyle") };
        look.Setters.Add(new Setter(Control.PaddingProperty, new Thickness(10)));
        look.Setters.Add(new Setter(FrameworkElement.MaxWidthProperty, 440.0));
        look.Setters.Add(new Setter(FrameworkElement.MaxHeightProperty, 640.0));
        var flyout = new Flyout { Content = list, FlyoutPresenterStyle = look, Placement = Microsoft.UI.Xaml.Controls.Primitives.FlyoutPlacementMode.TopEdgeAlignedLeft };
        foreach (var kind in Books.Catalog?.Steps ?? [])
        {
            var words = new StackPanel { VerticalAlignment = VerticalAlignment.Center, Children = { new TextBlock { Text = kind.Title, Style = Paint.Style("RowName") }, new TextBlock { Text = kind.About, Style = Paint.Style("Reading") } } };
            Grid.SetColumn(words, 1);
            var row = new Button
            {
                Style = Paint.Style("QuietButton"), HorizontalAlignment = HorizontalAlignment.Stretch, HorizontalContentAlignment = HorizontalAlignment.Stretch, Padding = new Thickness(12, 9, 12, 10),
                Content = new Grid { ColumnSpacing = 16, ColumnDefinitions = { new ColumnDefinition { Width = GridLength.Auto }, new ColumnDefinition() }, Children = { new KindSign { Kind = kind.Kind }, words } },
            };
            AutomationProperties.SetName(row, $"{kind.Title}. {kind.About}");
            row.Click += (_, _) => { flyout.Hide(); Add(kind.Kind); };
            list.Children.Add(row);
        }
        return flyout;
    }

    /// <summary>A new step at the end, open so that it can be filled in.</summary>
    internal StepRow Add(string kind)
    {
        var row = new StepRow(this, Editor.Add(kind));
        rows.Add(row);
        row.IsOpen = true;
        Changed(row);
        DispatcherQueue.TryEnqueue(() => { row.StartBringIntoView(); row.Focus(FocusState.Programmatic); });
        return row;
    }

    /// <summary>For the pictures.</summary>
    internal void Open(int step) => rows[step].IsOpen = true;

    /// <summary>One form at a time.</summary>
    internal void Opened(StepRow row) { foreach (var other in rows) if (other != row && other.IsOpen) other.IsOpen = false; }

    internal void Repeat(StepRow row)
    {
        rows.Insert(rows.IndexOf(row) + 1, new StepRow(this, Editor.Repeat(row.Step)));
        Changed(null);
    }

    internal void Move(StepRow row, int by)
    {
        var to = rows.IndexOf(row) + by;
        if (to < 0 || to >= rows.Count || !Editor.Move(row.Step, to)) return;
        rows.Move(rows.IndexOf(row), to);
        Changed(null);
        DispatcherQueue.TryEnqueue(() => row.Focus(FocusState.Programmatic));
    }

    internal void Remove(StepRow row)
    {
        Editor.Remove(row.Step);
        rows.Remove(row);
        Changed(null);
    }

    private void Restore(object sender, RoutedEventArgs args)
    {
        if (Editor.Restore() is not { } step) return;
        rows.Insert(Editor.Steps.ToList().IndexOf(step), new StepRow(this, step));
        Changed(null);
    }

    /// <summary>The list was put into another order with the mouse.</summary>
    private void Dropped(ListViewBase sender, DragItemsCompletedEventArgs args)
    {
        Editor.Arrange([.. rows.Select(r => r.Step)]);
        Changed(null);
    }

    /// <summary>A step says something else now; null when the order did.</summary>
    internal void Changed(StepRow? row)
    {
        // The names of other steps may follow the one that changed.
        foreach (var other in rows) other.Refresh();
        Mark();
        Judge();
    }

    private void Mark()
    {
        for (var i = 0; i < rows.Count; i++) rows[i].SetPlace(i == 0, i == rows.Count - 1);
        BackButton.Visibility = Editor.Removed is null ? Visibility.Collapsed : Visibility.Visible;
        BackButton.Content = $"Bring “{Editor.Removed?.Name}” back";
    }

    /// <summary>Copies a file of this computer beside the playbook, for the step that puts it on a server.</summary>
    internal async Task<string?> BringFile()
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
        Judge();
        if (Editor.Problems() is not [var first, ..]) return;
        if (first.Step is { } at) rows[at].Reveal(first);
        else
        {
            if (first.Field.StartsWith("rollout.", StringComparison.Ordinal)) showsOrder = true;
            if (first.Field.StartsWith("inputs.", StringComparison.Ordinal) && int.TryParse(first.Field.Split('.')[1], NumberStyles.None, CultureInfo.InvariantCulture, out var input)) openInput = input;
            ShowSide();
        }
        Judge();
    }

    private void Judge()
    {
        IReadOnlyList<Problem> problems = judges ? Editor.Problems() : [];
        for (var i = 0; i < rows.Count; i++) rows[i].Show([.. problems.Where(p => p.Step == i)]);
        foreach (var (field, error) in errors) error.Text = problems.FirstOrDefault(p => p.Step is null && p.Field == field)?.Text;
        // What the daemon does not say a place for, and that there is no step at all.
        var general = problems.FirstOrDefault(p => p.Step is null && !errors.ContainsKey(p.Field));
        StepsError.Text = general?.Text ?? "";
        StepsError.Visibility = general is null ? Visibility.Collapsed : Visibility.Visible;
    }

    // Beside the steps: what the playbook is, what it asks, and in which order

    private void ShowSide()
    {
        Side.Children.Clear();
        errors.Clear();
        Side.Children.Add(With("title", Fields.Labelled("Name", Fields.Text(Editor.Title, value => { Editor.Title = value; Tell("title"); Renamed?.Invoke(); }, "Name of the playbook"))));
        Side.Children.Add(With("about", Fields.Labelled("What it is for", Fields.Text(Editor.About, value => { Editor.About = value; Tell("about"); }, "What it is for", "One sentence"))));
        Side.Children.Add(With("hosts", Fields.Labelled("Servers it is meant for", Fields.Text(Editor.Hosts, value => { Editor.Hosts = value; Tell("hosts"); }, "Servers it is meant for", "role=web")),
            "Those with this tag are chosen at first. Empty: you choose before each run."));
        ShowInputs();
        ShowOrder();
        Side.Children.Add(With("on_fail", Fields.Labelled("If a step fails", Fields.Choice([new OfferChoice { Id = "stop", Title = "Leave it" }, new OfferChoice { Id = "rollback", Title = "Take it back" }], Editor.OnFail, id => { Editor.OnFail = id; Tell("on_fail"); }, "If a step fails", stretch: true)),
            "Taking back undoes what the run did on the servers where it failed, as far as that is possible."));
        Judge();
    }

    private void Tell(string field)
    {
        Editor.Forgive(field);
        Judge();
    }

    private StackPanel With(string field, FrameworkElement item, string about = "")
    {
        var panel = new StackPanel { Children = { item, (errors[field] = new FieldError()) } };
        if (about.Length > 0) panel.Children.Add(new TextBlock { Text = about, Style = Paint.Style("Quiet"), TextWrapping = TextWrapping.Wrap, TextTrimming = TextTrimming.None, Margin = new Thickness(0, 8, 0, 0) });
        return panel;
    }

    private void ShowInputs()
    {
        var all = new StackPanel { Spacing = 10, Children = { new TextBlock { Text = "What it asks before a run", Style = Paint.Style("FieldName") } } };
        for (var i = 0; i < Editor.Inputs.Count; i++) all.Children.Add(Input(i));
        var add = new HyperlinkButton { Content = "Add a question", Style = Paint.Style("LinkButton") };
        add.Click += (_, _) => { Editor.Inputs.Add(new BookInput { Required = true }); openInput = Editor.Inputs.Count - 1; ShowSide(); };
        all.Children.Add(add);
        Side.Children.Add(all);
    }

    private Border Input(int at)
    {
        var input = Editor.Inputs[at];
        string Field(string name) => $"inputs.{at}.{name}";
        var title = new TextBlock { Text = input.Heading.Length > 0 ? input.Heading : "New question", Style = Paint.Style("RowName") };
        var head = new Button { Style = Paint.Style("QuietButton"), HorizontalAlignment = HorizontalAlignment.Stretch, HorizontalContentAlignment = HorizontalAlignment.Left, Padding = new Thickness(20, 14, 20, 15), CornerRadius = new CornerRadius(6), Content = title };
        AutomationProperties.SetName(head, $"Question {title.Text}");
        head.Click += (_, _) => { openInput = openInput == at ? -1 : at; ShowSide(); };
        var panel = new StackPanel { Children = { head } };
        var box = new Border { Style = Paint.Style("FieldBox"), Padding = new Thickness(0), Child = panel };
        if (openInput != at) return box;

        var form = new StackPanel { Spacing = 18, Margin = new Thickness(20, 2, 20, 22) };
        panel.Children.Add(form);
        form.Children.Add(With(Field("label"), Fields.Labelled("Question", Fields.Text(input.Label, value => { input.Label = value; title.Text = input.Heading; Tell(Field("label")); }, "Question", "Version"))));
        form.Children.Add(With(Field("name"), Fields.Labelled("Short name", Fields.Text(input.Name, value => { input.Name = value.Trim(); title.Text = input.Heading; Tell(Field("name")); }, "Short name", "version")),
            input.Name.Length > 0 ? $"Write {{{{{input.Name}}}}} in a step, and the answer takes its place. In commands it is ${input.Name}." : "With it the steps find the answer."));
        if (Books.Secrets.Count > 0 || input.Secret.Length > 0)
            form.Children.Add(With(Field("secret"), Fields.Labelled("The answer comes from", Fields.Choice([new OfferChoice { Id = "", Title = "Whoever starts it" }, .. Books.Secrets.Union(input.Secret.Length > 0 ? [input.Secret] : []).Select(s => new OfferChoice { Id = s, Title = $"The secret “{s}”" })], input.Secret, id => { input.From(id); Tell(Field("secret")); DispatcherQueue.TryEnqueue(ShowSide); }, "The answer comes from"))));
        if (input.Secret.Length == 0)
        {
            form.Children.Add(With(Field("choices"), Fields.Labelled("Only one of these", Fields.Text(string.Join(", ", input.Choices), value => { input.Choices = [.. value.Split(',', StringSplitOptions.RemoveEmptyEntries | StringSplitOptions.TrimEntries)]; Tell(Field("choices")); }, "Only one of these", "stable, beta"))));
            form.Children.Add(With(Field("default"), Fields.Labelled("What is there at first", Fields.Text(input.Default, value => { input.Usually(value); Tell(Field("default")); }, "What is there at first")), input.Default.Length > 0 || input.Required ? "Empty: it has to be answered before each run." : "Empty: it can stay unanswered."));
        }
        var remove = new HyperlinkButton { Content = "Remove this question", Style = Paint.Style("LinkButton") };
        remove.Click += (_, _) => { Editor.Inputs.RemoveAt(at); openInput = -1; ShowSide(); };
        form.Children.Add(remove);
        return box;
    }

    /// <summary>In which order the servers take their turn: in words, and what they are made of on request.</summary>
    private void ShowOrder()
    {
        var words = new TextBlock { Text = BookWords.Order(Editor.Rollout) + ".", Style = Paint.Style("Reading"), Foreground = Paint.Brush("InkText") };
        var link = new HyperlinkButton { Content = showsOrder ? "Close" : "Change", Style = Paint.Style("LinkButton") };
        link.Click += (_, _) => { showsOrder = !showsOrder; ShowSide(); };
        var all = new StackPanel { Spacing = 10, Children = { new TextBlock { Text = "One after the other, or all at once", Style = Paint.Style("FieldName") }, words, link } };
        Side.Children.Add(all);
        if (!showsOrder) return;

        void Say(string field) { words.Text = BookWords.Order(Editor.Rollout) + "."; Tell(field); }
        var (at, isShare) = BookWords.AtOnce(Editor.Rollout.AtOnce);
        void SetAtOnce() { Editor.Rollout.AtOnce = at == 1 && !isShare ? null : isShare ? JsonValue.Create($"{at}%") : JsonValue.Create(at); Say("rollout.at_once"); }
        var unit = new ComboBox { MinWidth = 150, CornerRadius = (CornerRadius)Application.Current.Resources["FieldCorner"], Items = { new ComboBoxItem { Content = "servers", IsSelected = !isShare }, new ComboBoxItem { Content = "% of them", IsSelected = isShare } } };
        AutomationProperties.SetName(unit, "At once, unit");
        unit.SelectionChanged += (_, _) => { isShare = unit.SelectedIndex == 1; SetAtOnce(); };
        var form = new StackPanel { Spacing = 18, Margin = new Thickness(0, 12, 0, 0) };
        form.Children.Add(With("rollout.first", Fields.Labelled("These many first, alone", Fields.Number(Editor.Rollout.First, value => { Editor.Rollout.First = value is > 0 ? value : null; Say("rollout.first"); }, "These many first"))));
        form.Children.Add(With("rollout.at_once", Fields.Labelled("Then at once", new StackPanel { Orientation = Orientation.Horizontal, Spacing = 10, Children = { Fields.Number(at, value => { at = Math.Max(1, value ?? 1); SetAtOnce(); }, "At once", 1), unit } })));
        form.Children.Add(With("rollout.pause", Fields.Labelled("With a pause between them of", Fields.Duration(Editor.Rollout.Pause ?? "", value => { Editor.Rollout.Pause = value.Length > 0 ? value : null; Say("rollout.pause"); }, "Pause"))));
        form.Children.Add(With("rollout.stop_after", Fields.Labelled("Stop when this many have failed", Fields.Number(Editor.Rollout.StopAfter, value => { Editor.Rollout.StopAfter = value is > 0 ? value : null; Say("rollout.stop_after"); }, "Stop when this many have failed"))));
        all.Children.Add(form);
    }
}
