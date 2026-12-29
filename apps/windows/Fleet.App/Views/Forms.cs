// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

using Fleet.App.Controls;
using Microsoft.UI.Xaml.Automation.Peers;
using Windows.ApplicationModel.DataTransfer;

namespace Fleet.App.Views;

/// <summary>A few words in a color of their own that can change while they are shown. Without any they take no room.</summary>
internal sealed partial class Note : UserControl, IDrawn
{
    private readonly TextBlock words = new() { Style = Paint.Style("Reading"), IsTextSelectionEnabled = true };
    private string ink;

    public Note(string text = "", string ink = "InkText2", double above = 0, bool isQuiet = false)
    {
        this.ink = ink;
        if (isQuiet) (words.FontSize, words.LineHeight) = (12.5, 17);
        Margin = new Thickness(0, above, 0, 0);
        (Content, IsTabStop) = (words, false);
        AutomationProperties.SetLiveSetting(words, AutomationLiveSetting.Polite);
        Text = text;
        Redraw();
    }

    public string Text
    {
        get => words.Text;
        set { words.Text = value; Visibility = value.Length > 0 ? Visibility.Visible : Visibility.Collapsed; }
    }

    public string Ink { set { ink = value; Redraw(); } }
    public void Redraw() => words.Foreground = Paint.Brush(ink);
}

/// <summary>What becomes of something that was filled in: that it is on its way, or what is wrong with it.</summary>
internal sealed partial class Sending : StackPanel
{
    private readonly MainWindow main = MainWindow.Current;
    private readonly Note words = new();
    private readonly bool asksHere;
    private bool agreed;

    /// <summary>In a dialog there can be no second one, so a question of the rules is asked right here.</summary>
    public Sending(bool asksHere = false, double above = 12)
    {
        (this.asksHere, Margin) = (asksHere, new Thickness(0, above, 0, 0));
        Children.Add(words);
        Visibility = Visibility.Collapsed;
    }

    public bool IsBusy { get; private set; }
    /// <summary>Something waits for a yes, which the next press gives.</summary>
    public event Action<bool>? Asks;

    public void Say(string text, string ink = "InkRed")
    {
        (words.Text, words.Ink) = (text, ink);
        Visibility = text.Length > 0 ? Visibility.Visible : Visibility.Collapsed;
        // It may stand below everything in a dialog that has to be scrolled.
        if (asksHere && text.Length > 0) DispatcherQueue.TryEnqueue(() => { UpdateLayout(); StartBringIntoView(); });
    }

    /// <summary>Something else was filled in: the yes was not about that.</summary>
    public void Forget()
    {
        if (IsBusy) return;
        if (agreed) { agreed = false; Asks?.Invoke(false); }
        Say("");
    }

    /// <summary>Does it, with a question when the rules want one. True when it was done. What works alone needs no client: the made-up fleet can do it, too.</summary>
    public async Task<bool> Send(Control form, Func<FleetClient, bool, Task> work, string about = "", bool worksAlone = false)
    {
        if (IsBusy) return false;
        (IsBusy, form.IsEnabled) = (true, false);
        Say("Waiting for Fleet", "InkText2");
        try
        {
            if (asksHere)
            {
                if (main.Model.Client is not { } client && !(worksAlone && main.Model.IsDemo)) throw new FleetError(0, "offline", "Connect to Fleet to do this");
                await work(main.Model.Client!, agreed);
            }
            else await main.Carry(work, about);
            Say("");
            return true;
        }
        catch (OperationCanceledException) { Say(""); }
        catch (FleetError wants) when (asksHere && wants.WantsConfirmation && !agreed)
        {
            agreed = true;
            Asks?.Invoke(true);
            Say(string.Join('\n', [wants.Message, .. wants.Conditions.Select(c => $"{c.Label}: {c.Value}")]), "InkAmber");
        }
        catch (Exception problem)
        {
            if (problem is not FleetError) Log.Write("form", problem);
            Say((problem as FleetError)?.Hint is { } hint ? $"{problem.Message}. {hint}" : problem.Message);
        }
        finally { (IsBusy, form.IsEnabled) = (false, true); }
        return false;
    }
}

/// <summary>A question with something to fill in. It stays open until what it asks for was done.</summary>
internal abstract partial class FormDialog : ContentDialog
{
    protected MainWindow Main { get; } = MainWindow.Current;
    protected StackPanel Form { get; } = new();
    /// <summary>What stands below the form and does not scroll with it.</summary>
    protected StackPanel Foot { get; } = new();
    protected Sending Status { get; } = new(asksHere: true);
    private readonly ContentControl holder = new() { IsTabStop = false, HorizontalContentAlignment = HorizontalAlignment.Stretch };
    private readonly string yes;

    protected FormDialog(string title, string about, string yes, double width = 460)
    {
        this.yes = yes;
        Style = Paint.Style("DefaultContentDialogStyle");
        (Title, PrimaryButtonText, CloseButtonText, DefaultButton) = (title, yes, "Cancel", ContentDialogButton.Primary);
        if (about.Length > 0) Form.Children.Add(new TextBlock { Text = about, Style = Paint.Style("Reading") });
        holder.Content = Form;
        // What it says stays in sight, however long the form is.
        Foot.Children.Add(Status);
        Grid.SetRow(Foot, 1);
        Content = new Grid { Width = width, RowDefinitions = { new(), new() { Height = GridLength.Auto } }, Children = { new ScrollViewer { Style = Paint.Style("PageScroller"), Content = holder }, Foot } };
        Status.Asks += asks => PrimaryButtonText = asks ? $"{yes} all the same" : yes;
        PrimaryButtonClick += async (_, args) =>
        {
            args.Cancel = true; // it closes when it was done
            await Press();
        };
    }

    /// <summary>What the main button does.</summary>
    internal async Task Press()
    {
        if (!Ready) return;
        if (!await Status.Send(holder, Do, worksAlone: WorksAlone)) IsPrimaryButtonEnabled = Ready;
        else if (Done()) Hide();
    }

    /// <summary>Whether all is filled in that it needs.</summary>
    protected abstract bool Ready { get; }
    protected abstract Task Do(FleetClient client, bool yes);
    /// <summary>It does not need the client but the model, so the made-up fleet can do it, too.</summary>
    protected virtual bool WorksAlone => false;
    /// <summary>It was done. False when there is still something to show.</summary>
    protected virtual bool Done() => true;

    /// <summary>Something was filled in.</summary>
    protected void Check()
    {
        Status.Forget();
        IsPrimaryButtonEnabled = Ready;
    }

    /// <summary>From now on it only shows something.</summary>
    protected void Show(FrameworkElement what, string title, string close = "Done")
    {
        (holder.Content, Title, PrimaryButtonText, CloseButtonText, DefaultButton) = (what, title, "", close, ContentDialogButton.None);
    }
}

/// <summary>Small things that several forms have.</summary>
internal static class Inputs
{
    /// <summary>One server to choose.</summary>
    public static ComboBox Server(string now, Action<string> set, string title = "Server")
    {
        var main = MainWindow.Current;
        var list = Fields.List([.. main.Model.Servers.Select(s => new OfferChoice { Id = s.Name, Title = s.Group.Length > 0 ? $"{s.Name} · {s.Group}" : s.Name })], now, set, title);
        list.PlaceholderText = "Choose a server";
        return list;
    }

    /// <summary>A box to tick. The words wrap, as they can be a whole sentence.</summary>
    public static CheckBox Tick(string text, bool now, Action<bool> set, string about = "")
    {
        var words = new TextBlock { Text = text, Style = Paint.Style("Plain"), TextWrapping = TextWrapping.Wrap };
        FrameworkElement content = words;
        if (about.Length > 0) content = new StackPanel { Children = { words, new TextBlock { Text = about, Style = Paint.Style("Quiet"), TextWrapping = TextWrapping.Wrap } } };
        var box = new CheckBox { Content = content, IsChecked = now, MinHeight = 30, MinWidth = 0 };
        AutomationProperties.SetName(box, about.Length > 0 ? $"{text}, {about}" : text);
        box.Click += (_, _) => set(box.IsChecked == true);
        return box;
    }

    /// <summary>Copies a text and says for a moment that it did.</summary>
    public static Button Copy(string text, string title, string style = "SoftButton", bool isSecret = false)
    {
        Button button = null!;
        button = Pane.Act(title, null, async () =>
        {
            var data = new DataPackage();
            data.SetText(text);
            // A secret is for one paste: neither the history of the clipboard nor other computers shall have it.
            if (isSecret) Clipboard.SetContentWithOptions(data, new ClipboardContentOptions { IsAllowedInHistory = false, IsRoamable = false }); else Clipboard.SetContent(data);
            ((TextBlock)button.Content).Text = "Copied";
            await Task.Delay(2000);
            ((TextBlock)button.Content).Text = title;
        }, style);
        return button;
    }

    /// <summary>A sentence that explains, in the color of quiet text whatever the theme.</summary>
    public static TextBlock About(string text, double above = 0) => new() { Text = text, Style = Paint.Style("Reading"), Margin = new Thickness(0, above, 0, 0) };
}
